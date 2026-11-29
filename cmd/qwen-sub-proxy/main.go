// Command qwen-sub-proxy exposes the Qwen subscription (chat.qwen.ai Plus/Pro)
// as a local endpoint so that other tools — ZCode in particular — can use it
// as a regular API-key provider.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"time"

	"qwen-sub-proxy/internal/config"
	"qwen-sub-proxy/internal/creds"
	"qwen-sub-proxy/internal/gateway"
	"qwen-sub-proxy/internal/oauth"
	"qwen-sub-proxy/internal/proxy"
	"qwen-sub-proxy/internal/tokenmgr"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	command := os.Args[1]
	args := os.Args[2:]

	var err error
	switch command {
	case "serve":
		err = runServe(args)
	case "login":
		err = runLogin(args)
	case "status":
		err = runStatus(args)
	case "logout":
		err = runLogout(args)
	case "models":
		err = runModels(args)
	case "healthcheck":
		err = runHealthcheck(args)
	case "admin-key":
		err = runAdminKey(args)
	case "help", "-h", "--help":
		usage()
		return
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n\n", command)
		usage()
		os.Exit(2)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `qwen-sub-proxy %s - use a chat.qwen.ai subscription from other AI tools

Usage:
  qwen-sub-proxy serve [--host H] [--port P] [--home DIR] [--config FILE]
                       [--credentials FILE] [--client-key-file FILE]
                       [--admin-key-file FILE]
                       [--clamp-thinking-budget true|false]
                       [--cache-mode off|auto] [--cache-ttl 5m|1h]
  qwen-sub-proxy login [--no-browser] [--home DIR] [--config FILE] [--credentials FILE]
  qwen-sub-proxy status [--home DIR] [--config FILE] [--credentials FILE]
  qwen-sub-proxy models [--home DIR] [--config FILE] [--credentials FILE]
  qwen-sub-proxy logout [--home DIR] [--config FILE] [--credentials FILE]
  qwen-sub-proxy healthcheck [--port P] [--home DIR] [--config FILE]
  qwen-sub-proxy admin-key [--home DIR] [--config FILE]

Precedence is flags, then environment, then config.json, then built-in defaults.
A missing config.json keeps today's defaults (127.0.0.1:8791). The admin API
stays off until an admin key exists. Serve logs never print keys.

Environment:
  %s   configuration directory (default ~/.config/qwen-sub-proxy)
  %s    local client key
  %s configuration file
`, config.Version, config.EnvHome, config.EnvClientKey, config.EnvConfig)
}

func pathFlags(fs *flag.FlagSet) {
	fs.String("home", "", "configuration directory")
	fs.String("config", "", "configuration file")
	fs.String("credentials", "", "credentials file")
}

func visitedFlags(fs *flag.FlagSet) map[string]string {
	out := map[string]string{}
	fs.Visit(func(f *flag.Flag) {
		out[f.Name] = f.Value.String()
	})
	return out
}

func loadRuntime(fs *flag.FlagSet) (*config.Runtime, map[string]string, error) {
	flags := visitedFlags(fs)
	logger := log.New(os.Stderr, "", log.LstdFlags)
	rt, err := config.Load(flags, logger)
	if err != nil {
		return nil, nil, err
	}
	return rt, flags, nil
}

func newOAuth(cur config.Settings) *oauth.Client {
	client := oauth.NewClient(cur.UserAgent)
	applyOAuth(client, cur)
	return client
}

func applyOAuth(client *oauth.Client, cur config.Settings) {
	if client == nil {
		return
	}
	client.UserAge = cur.UserAgent
	client.BaseURL = cur.OAuthBaseURL
	client.ClientID = cur.OAuthClientID
	client.Scope = cur.OAuthScope
	client.WebOrigin = cur.OAuthWebOrigin
	if client.HTTP == nil {
		client.HTTP = &http.Client{}
	}
	if cur.OAuthTimeout > 0 {
		client.HTTP.Timeout = cur.OAuthTimeout
	}
}

func newGateway(cur config.Settings) *gateway.Client {
	client := gateway.NewClient(cur.UserAgent)
	client.Apply(gateway.ApplyConfig{
		UserAgent:       cur.UserAgent,
		BaseURL:         cur.GatewayBaseURL,
		HeaderTimeout:   cur.HeaderTimeout,
		DialTimeout:     cur.DialTimeout,
		FollowRedirects: cur.FollowRedirects,
	})
	return client
}

// liveRefresher applies the current OAuth settings on every refresh so a
// hot reload of the token endpoint takes effect without a restart.
type liveRefresher struct {
	client  *oauth.Client
	current func() config.Settings
}

func (l liveRefresher) Refresh(ctx context.Context, refreshToken string) (*oauth.Tokens, error) {
	if l.current != nil {
		applyOAuth(l.client, l.current())
	}
	return l.client.Refresh(ctx, refreshToken)
}

func openManager(cur config.Settings, current func() config.Settings) (*tokenmgr.Manager, error) {
	client := newOAuth(cur)
	manager, err := tokenmgr.New(cur.CredentialsPath, liveRefresher{client: client, current: current})
	if err != nil {
		if errors.Is(err, creds.ErrNotFound) {
			return nil, errors.New("no credentials found, run `qwen-sub-proxy login` first")
		}
		return nil, err
	}
	manager.SetLeeway(cur.RefreshLeeway)
	return manager, nil
}

func requireLoopback(host string) error {
	if strings.EqualFold(host, "localhost") {
		return nil
	}
	ip := net.ParseIP(host)
	if ip == nil || !ip.IsLoopback() {
		return fmt.Errorf("refusing to listen on %s: only loopback addresses are allowed", host)
	}
	return nil
}

// runServe starts the proxy.
func runServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	fs.String("host", "", "bind address (loopback only)")
	fs.Int("port", 0, "listen port")
	fs.String("client-key-file", "", "file containing the local client key")
	fs.String("admin-key-file", "", "file containing the admin key")
	fs.String("clamp-thinking-budget", "", "true or false; keep thinking_budget below the max token limit")
	fs.String("cache-mode", "", "off or auto; auto stamps explicit cache_control")
	fs.String("cache-ttl", "", "5m or 1h; 1h is written only for qwen4 models")
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, flags, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	if err := requireLoopback(cur.ListenHost); err != nil {
		return err
	}
	manager, err := openManager(cur, rt.Current)
	if err != nil {
		return err
	}
	logger := log.New(os.Stderr, "", log.LstdFlags)
	server := proxy.New(proxy.Options{
		Tokens:          manager,
		Gateway:         newGateway(cur),
		Logger:          logger,
		Version:         config.Version,
		Current:         rt.Current,
		Reload:          func() error { return rt.Reload(true) },
		ReplaceConfig:   rt.ReplaceFile,
		RestartRequired: rt.RestartRequired,
	})

	addr := net.JoinHostPort(cur.ListenHost, strconv.Itoa(cur.ListenPort))
	httpServer := &http.Server{
		Addr:              addr,
		Handler:           server.Handler(),
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	hup := make(chan os.Signal, 1)
	signal.Notify(hup, syscall.SIGHUP)
	go func() {
		defer signal.Stop(hup)
		for {
			select {
			case <-ctx.Done():
				return
			case <-hup:
				_ = rt.Reload(true)
			}
		}
	}()
	go rt.Watch(ctx)

	errCh := make(chan error, 1)
	go func() {
		fmt.Printf("qwen-sub-proxy %s listening on http://%s\n", config.Version, addr)
		keyFile := filepath.Join(cur.Home, creds.LocalKeyName)
		if path := strings.TrimSpace(flags["client-key-file"]); path != "" {
			keyFile = path
		}
		// The key itself is deliberately not printed here: the service log
		// would expose it. `qwen-sub-proxy status` prints it on demand.
		fmt.Printf("local api key file: %s\n", keyFile)
		fmt.Printf("use it in your client as base URL http://%s/v1\n", addr)
		if cur.AdminKey != "" {
			fmt.Println("admin api enabled")
		}
		if err := httpServer.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
			return
		}
		errCh <- nil
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return httpServer.Shutdown(shutdownCtx)
	}
}

// runLogin performs the OAuth device flow.
func runLogin(args []string) error {
	fs := flag.NewFlagSet("login", flag.ExitOnError)
	noBrowser := fs.Bool("no-browser", false, "do not open the browser automatically")
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, _, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	client := newOAuth(cur)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	device, err := client.DeviceCode(ctx)
	if err != nil {
		return fmt.Errorf("start device authorization: %w", err)
	}

	authorizationURL := client.AuthorizationURL(device.UserCode)
	fmt.Printf("open this URL to authorize: %s\n", authorizationURL)
	fmt.Printf("code: %s\n", device.UserCode)
	if !*noBrowser {
		if err := openBrowser(authorizationURL); err != nil {
			fmt.Fprintf(os.Stderr, "could not open the browser: %v\n", err)
		}
	}

	retryPath := filepath.Join(cur.Home, "oauth-retry-after")
	tokens, err := pollForToken(ctx, client, device, retryPath)
	if err != nil {
		return err
	}

	stored := &creds.Credentials{
		AccessToken:  tokens.AccessToken,
		RefreshToken: tokens.RefreshToken,
		TokenType:    tokens.TokenType,
		Scope:        tokens.Scope,
		ExpiresAt:    time.Now().Add(time.Duration(tokens.ExpiresIn) * time.Second).Unix(),
		Revision:     1,
	}
	if info, err := client.UserInfo(ctx, tokens.AccessToken); err == nil {
		stored.MemberType = info.MemberType
		stored.Email = info.Email
		stored.Name = info.Name
	}
	if err := creds.Save(cur.CredentialsPath, stored); err != nil {
		return err
	}

	fmt.Printf("authorized: plan=%s email=%s\n", stored.MemberType, stored.Email)
	fmt.Printf("credentials stored in %s\n", cur.CredentialsPath)
	return nil
}

// pollForToken waits for the user to approve the device authorization.
func pollForToken(ctx context.Context, client *oauth.Client, device *oauth.DeviceAuth, retryPath string) (*oauth.Tokens, error) {
	if err := waitRetryFile(ctx, retryPath); err != nil {
		return nil, err
	}
	deadline := time.Now().Add(time.Duration(device.ExpiresIn) * time.Second)
	interval := time.Duration(device.Interval) * time.Second
	if interval <= 0 {
		interval = 5 * time.Second
	}
	for {
		if time.Now().After(deadline) {
			return nil, errors.New("authorization timed out, run the login command again")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(interval):
		}

		tokens, err := client.Exchange(ctx, device.DeviceCode)
		if err == nil {
			_ = os.Remove(retryPath)
			return tokens, nil
		}
		next, cont := oauth.PollBackoff(interval, err)
		if !cont {
			return nil, fmt.Errorf("authorization failed: %w", err)
		}
		var oauthErr *oauth.Error
		if errors.As(err, &oauthErr) && (oauthErr.Status == http.StatusTooManyRequests || oauthErr.Status >= 500) {
			persistRetryAfter(retryPath, time.Now().Add(next))
		}
		interval = next
	}
}

func persistRetryAfter(path string, until time.Time) {
	_ = os.WriteFile(path, []byte(strconv.FormatInt(until.Unix(), 10)+"\n"), 0o600)
}

// waitRetryFile pauses a restarted login until a persisted Retry-After
// deadline. The wait is capped so a stale file cannot block login for long.
func waitRetryFile(ctx context.Context, path string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
	if err != nil {
		return nil
	}
	delay := time.Until(time.Unix(sec, 0))
	if delay <= 0 {
		return nil
	}
	if delay > 60*time.Second {
		delay = 60 * time.Second
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// runStatus prints the state of the subscription and the local key.
func runStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, _, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	stored, err := creds.Load(cur.CredentialsPath)
	if errors.Is(err, creds.ErrNotFound) {
		fmt.Println("logged_in: false")
		return nil
	}
	if err != nil {
		return err
	}

	fmt.Printf("logged_in: true\n")
	fmt.Printf("member_type: %s\n", stored.MemberType)
	if stored.Email != "" {
		fmt.Printf("email: %s\n", stored.Email)
	}
	fmt.Printf("token_expires_in: %s\n", creds.ExpiresIn(stored).Round(time.Second))
	if cur.ClientKey != "" {
		fmt.Printf("local_api_key: %s\n", cur.ClientKey)
	}
	fmt.Printf("base_url: http://%s/v1\n", net.JoinHostPort(cur.ListenHost, strconv.Itoa(cur.ListenPort)))
	fmt.Printf("gateway: %s\n", cur.GatewayBaseURL)
	fmt.Printf("credential_lock: %s\n", creds.LockMethod())
	if cur.AdminKey == "" {
		fmt.Println("admin_api: disabled")
	} else {
		fmt.Println("admin_api: configured")
	}
	return nil
}

// runModels prints the gateway model catalog.
func runModels(args []string) error {
	fs := flag.NewFlagSet("models", flag.ExitOnError)
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, _, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	manager, err := openManager(cur, rt.Current)
	if err != nil {
		return err
	}
	ctx := context.Background()
	token, err := manager.AccessToken(ctx)
	if err != nil {
		return err
	}
	client := newGateway(cur)
	catalog, err := client.Models(ctx, token)
	var status *gateway.StatusError
	if errors.As(err, &status) && status.Status == http.StatusUnauthorized {
		token, err = manager.ForceRefresh(ctx, token)
		if err != nil {
			return err
		}
		catalog, err = client.Models(ctx, token)
	}
	if err != nil {
		return err
	}
	for _, model := range catalog.Data {
		fmt.Printf("%s\tcontext=%d\tinput=%s\n", model.ID, model.ContextWindowTokens, strings.Join(model.InputModalities, ","))
	}
	return nil
}

// runLogout revokes the refresh token and deletes the stored credentials.
func runLogout(args []string) error {
	fs := flag.NewFlagSet("logout", flag.ExitOnError)
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, _, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	stored, err := creds.Load(cur.CredentialsPath)
	if errors.Is(err, creds.ErrNotFound) {
		fmt.Println("already logged out")
		return nil
	}
	if err != nil {
		return err
	}

	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	client := newOAuth(cur)
	if err := client.Revoke(ctx, stored.RefreshToken); err != nil {
		fmt.Fprintf(os.Stderr, "warning: server side revoke failed: %v\n", err)
	}
	if err := creds.Delete(cur.CredentialsPath); err != nil {
		return err
	}
	fmt.Println("logged out, local credentials removed")
	return nil
}

// runHealthcheck probes a running proxy instance.
func runHealthcheck(args []string) error {
	fs := flag.NewFlagSet("healthcheck", flag.ExitOnError)
	fs.Int("port", 0, "proxy port")
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, _, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	if cur.ClientKey == "" {
		return errors.New("local client key is empty")
	}

	url := fmt.Sprintf("http://%s/health", net.JoinHostPort(cur.ListenHost, strconv.Itoa(cur.ListenPort)))
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+cur.ClientKey)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("healthcheck failed: status %d: %s", resp.StatusCode, body)
	}
	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil {
		return err
	}
	fmt.Printf("proxy ok: %v\n", payload)
	return nil
}

// runAdminKey creates the admin key file. Serve does not create it.
func runAdminKey(args []string) error {
	fs := flag.NewFlagSet("admin-key", flag.ExitOnError)
	pathFlags(fs)
	if err := fs.Parse(args); err != nil {
		return err
	}
	rt, _, err := loadRuntime(fs)
	if err != nil {
		return err
	}
	cur := rt.Current()
	path := filepath.Join(cur.Home, "admin-key")
	key, err := creds.EnsureLocalKey(path)
	if err != nil {
		return err
	}
	fmt.Printf("admin_api_key: %s\n", key)
	fmt.Printf("admin key file: %s\n", path)
	fmt.Println("restart the proxy, or send SIGHUP, so serve reads the new file")
	return nil
}

// openBrowser opens the authorization URL in the default browser.
func openBrowser(url string) error {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	return cmd.Start()
}

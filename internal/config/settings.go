package config

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"qwen-sub-proxy/internal/creds"
)

// Environment variables. Command flags outrank these, and these outrank
// config.json. Unset variables leave the file or the built-in default.
const (
	EnvHost            = "QWEN_SUB_PROXY_HOST"
	EnvPort            = "QWEN_SUB_PROXY_PORT"
	EnvAdminKey        = "QWEN_SUB_PROXY_ADMIN_KEY"
	EnvConfig          = "QWEN_SUB_PROXY_CONFIG"
	EnvCredentials     = "QWEN_SUB_PROXY_CREDENTIALS"
	EnvOAuthBaseURL    = "QWEN_SUB_PROXY_OAUTH_BASE_URL"
	EnvOAuthClientID   = "QWEN_SUB_PROXY_OAUTH_CLIENT_ID"
	EnvOAuthScope      = "QWEN_SUB_PROXY_OAUTH_SCOPE"
	EnvOAuthWebOrigin  = "QWEN_SUB_PROXY_OAUTH_WEB_ORIGIN"
	EnvOAuthTimeout    = "QWEN_SUB_PROXY_OAUTH_TIMEOUT"
	EnvRefreshLeeway   = "QWEN_SUB_PROXY_REFRESH_LEEWAY"
	EnvGatewayBaseURL  = "QWEN_SUB_PROXY_GATEWAY_BASE_URL"
	EnvUserAgent       = "QWEN_SUB_PROXY_USER_AGENT"
	EnvHeaderTimeout   = "QWEN_SUB_PROXY_HEADER_TIMEOUT"
	EnvStreamIdle      = "QWEN_SUB_PROXY_STREAM_IDLE_TIMEOUT"
	EnvStreamMaxLife   = "QWEN_SUB_PROXY_STREAM_MAX_LIFETIME"
	EnvDialTimeout     = "QWEN_SUB_PROXY_DIAL_TIMEOUT"
	EnvMaxBodyBytes    = "QWEN_SUB_PROXY_MAX_BODY_BYTES"
	EnvFollowRedirects = "QWEN_SUB_PROXY_FOLLOW_REDIRECTS"
	EnvModelsTTL       = "QWEN_SUB_PROXY_MODELS_TTL"
	EnvChatMode        = "QWEN_SUB_PROXY_CHAT_MODE"
	EnvResponsesMode   = "QWEN_SUB_PROXY_RESPONSES_MODE"
	EnvMessagesMode    = "QWEN_SUB_PROXY_MESSAGES_MODE"
	EnvThinkingInject  = "QWEN_SUB_PROXY_THINKING_INJECT"
	EnvThinkingEffort  = "QWEN_SUB_PROXY_THINKING_EFFORT"
	EnvClampThinking   = "QWEN_SUB_PROXY_CLAMP_THINKING_BUDGET"
	EnvCacheMode       = "QWEN_SUB_PROXY_CACHE_MODE"
	EnvCacheTTL        = "QWEN_SUB_PROXY_CACHE_TTL"
	EnvApplyOutputCap  = "QWEN_SUB_PROXY_APPLY_OUTPUT_CAP"
	EnvReloadInterval  = "QWEN_SUB_PROXY_RELOAD_INTERVAL"
	EnvLogLevel        = "QWEN_SUB_PROXY_LOG_LEVEL"
)

// Settings is the process-wide configuration after flags, environment and
// the file have been merged. Secret fields are present in memory and must
// not be logged or returned verbatim.
type Settings struct {
	ListenHost string
	ListenPort int

	ClientKey string
	AdminKey  string

	Home            string
	ConfigPath      string
	CredentialsPath string

	OAuthBaseURL   string
	OAuthClientID  string
	OAuthScope     string
	OAuthWebOrigin string
	OAuthTimeout   time.Duration
	RefreshLeeway  time.Duration

	GatewayBaseURL    string
	UserAgent         string
	HeaderTimeout     time.Duration
	StreamIdleTimeout time.Duration
	StreamMaxLifetime time.Duration
	DialTimeout       time.Duration
	MaxBodyBytes      int64
	FollowRedirects   bool

	ModelsCacheTTL time.Duration

	ChatMode      string
	ResponsesMode string
	MessagesMode  string

	ThinkingInject      bool
	ThinkingEffort      string
	ClampThinkingBudget bool
	ApplyOutputCap      bool

	// CacheMode is "off" or "auto". Off leaves chat bytes alone so the
	// gateway's implicit prefix cache can hit. Auto stamps explicit
	// cache_control the way the Qwen Code DashScope provider does.
	CacheMode string
	// CacheTTL is "5m" or "1h". The 1h tier is written only for qwen4 models.
	CacheTTL string

	ReloadPollInterval time.Duration
	LogLevel           string
}

// KeyInfo reports whether a secret is configured without revealing it.
type KeyInfo struct {
	Configured bool `json:"configured"`
	Length     int  `json:"length"`
}

// PublicView is the admin-facing configuration. It has no secret values.
type PublicView struct {
	Listen struct {
		Host string `json:"host"`
		Port int    `json:"port"`
	} `json:"listen"`
	Auth struct {
		ClientKey KeyInfo `json:"client_key"`
		AdminKey  KeyInfo `json:"admin_key"`
	} `json:"auth"`
	Paths struct {
		Home        string `json:"home"`
		Config      string `json:"config"`
		Credentials string `json:"credentials"`
	} `json:"paths"`
	OAuth struct {
		BaseURL       string `json:"base_url"`
		ClientID      string `json:"client_id"`
		Scope         string `json:"scope"`
		WebOrigin     string `json:"web_origin"`
		Timeout       string `json:"timeout"`
		RefreshLeeway string `json:"refresh_leeway"`
	} `json:"oauth"`
	Gateway struct {
		BaseURL           string `json:"base_url"`
		UserAgent         string `json:"user_agent"`
		HeaderTimeout     string `json:"header_timeout"`
		StreamIdleTimeout string `json:"stream_idle_timeout"`
		StreamMaxLifetime string `json:"stream_max_lifetime"`
		DialTimeout       string `json:"dial_timeout"`
		MaxBodyBytes      int64  `json:"max_body_bytes"`
		FollowRedirects   bool   `json:"follow_redirects"`
	} `json:"gateway"`
	Models struct {
		CacheTTL string `json:"cache_ttl"`
	} `json:"models"`
	Upstream struct {
		Chat      string `json:"chat"`
		Responses string `json:"responses"`
		Messages  string `json:"messages"`
	} `json:"upstream"`
	Thinking struct {
		Inject        bool   `json:"inject"`
		DefaultEffort string `json:"default_effort"`
		ClampBudget   bool   `json:"clamp_budget"`
	} `json:"thinking"`
	Cache struct {
		Mode string `json:"mode"`
		TTL  string `json:"ttl"`
	} `json:"cache"`
	Limits struct {
		ApplyOutputCap bool `json:"apply_output_cap"`
	} `json:"limits"`
	Reload struct {
		PollInterval string `json:"poll_interval"`
	} `json:"reload"`
	Log struct {
		Level string `json:"level"`
	} `json:"log"`
	RestartRequired []string `json:"restart_required"`
}

// Redacted returns the non-secret view of s. restartRequired lists fields
// whose file or environment value cannot apply until the process restarts.
func (s Settings) Redacted(restartRequired []string) PublicView {
	if restartRequired == nil {
		restartRequired = []string{}
	}
	var view PublicView
	view.Listen.Host = s.ListenHost
	view.Listen.Port = s.ListenPort
	view.Auth.ClientKey = KeyInfo{Configured: s.ClientKey != "", Length: len(s.ClientKey)}
	view.Auth.AdminKey = KeyInfo{Configured: s.AdminKey != "", Length: len(s.AdminKey)}
	view.Paths.Home = s.Home
	view.Paths.Config = s.ConfigPath
	view.Paths.Credentials = s.CredentialsPath
	view.OAuth.BaseURL = s.OAuthBaseURL
	view.OAuth.ClientID = s.OAuthClientID
	view.OAuth.Scope = s.OAuthScope
	view.OAuth.WebOrigin = s.OAuthWebOrigin
	view.OAuth.Timeout = s.OAuthTimeout.String()
	view.OAuth.RefreshLeeway = s.RefreshLeeway.String()
	view.Gateway.BaseURL = s.GatewayBaseURL
	view.Gateway.UserAgent = s.UserAgent
	view.Gateway.HeaderTimeout = s.HeaderTimeout.String()
	view.Gateway.StreamIdleTimeout = s.StreamIdleTimeout.String()
	view.Gateway.StreamMaxLifetime = s.StreamMaxLifetime.String()
	view.Gateway.DialTimeout = s.DialTimeout.String()
	view.Gateway.MaxBodyBytes = s.MaxBodyBytes
	view.Gateway.FollowRedirects = s.FollowRedirects
	view.Models.CacheTTL = s.ModelsCacheTTL.String()
	view.Upstream.Chat = s.ChatMode
	view.Upstream.Responses = s.ResponsesMode
	view.Upstream.Messages = s.MessagesMode
	view.Thinking.Inject = s.ThinkingInject
	view.Thinking.DefaultEffort = s.ThinkingEffort
	view.Thinking.ClampBudget = s.ClampThinkingBudget
	view.Cache.Mode = s.CacheMode
	view.Cache.TTL = s.CacheTTL
	view.Limits.ApplyOutputCap = s.ApplyOutputCap
	view.Reload.PollInterval = s.ReloadPollInterval.String()
	view.Log.Level = s.LogLevel
	view.RestartRequired = restartRequired
	return view
}

func builtinDefaults() Settings {
	return Settings{
		ListenHost:          DefaultHost,
		ListenPort:          DefaultPort,
		OAuthBaseURL:        "https://auth.qwen.ai",
		OAuthClientID:       "qwen-code-cli",
		OAuthScope:          "model:invoke profile:read",
		OAuthWebOrigin:      "https://chat.qwen.ai",
		OAuthTimeout:        30 * time.Second,
		RefreshLeeway:       60 * time.Second,
		GatewayBaseURL:      "https://api.qwen.ai/compatible-mode/v1",
		UserAgent:           UserAgent(),
		HeaderTimeout:       120 * time.Second,
		DialTimeout:         10 * time.Second,
		MaxBodyBytes:        32 << 20,
		FollowRedirects:     false,
		ModelsCacheTTL:      10 * time.Minute,
		ChatMode:            "passthrough",
		ResponsesMode:       "convert",
		MessagesMode:        "convert",
		ThinkingInject:      false,
		ThinkingEffort:      "medium",
		ClampThinkingBudget: true,
		ApplyOutputCap:      false,
		CacheMode:           "off",
		CacheTTL:            "5m",
		ReloadPollInterval:  2 * time.Second,
		LogLevel:            "info",
	}
}

type frozenPaths struct {
	ListenHost      string
	ListenPort      int
	Home            string
	ConfigPath      string
	CredentialsPath string
}

// discoverConfigPath picks the file to read before the file itself can
// influence the location. Flag, then environment, then the default home.
func discoverConfigPath(env, flags map[string]string) (string, error) {
	if path := strings.TrimSpace(flags["config"]); path != "" {
		return path, nil
	}
	if path := strings.TrimSpace(env[EnvConfig]); path != "" {
		return path, nil
	}
	home, err := discoverHome(env, flags, nil)
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "config.json"), nil
}

func discoverHome(env, flags map[string]string, doc *fileDoc) (string, error) {
	if path := strings.TrimSpace(flags["home"]); path != "" {
		return path, nil
	}
	if path := strings.TrimSpace(env[EnvHome]); path != "" {
		return path, nil
	}
	if doc != nil && doc.Paths != nil && doc.Paths.Home != nil && strings.TrimSpace(*doc.Paths.Home) != "" {
		return strings.TrimSpace(*doc.Paths.Home), nil
	}
	base, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, ".config", "qwen-sub-proxy"), nil
}

func assemble(doc *fileDoc, env, flags map[string]string, pin *frozenPaths) (Settings, error) {
	s := builtinDefaults()
	if err := applyFile(&s, doc); err != nil {
		return Settings{}, err
	}
	if err := applyEnv(&s, env); err != nil {
		return Settings{}, err
	}
	if err := applyFlags(&s, flags); err != nil {
		return Settings{}, err
	}

	home, err := discoverHome(env, flags, doc)
	if err != nil {
		return Settings{}, err
	}
	s.Home = home
	if strings.TrimSpace(flags["config"]) != "" {
		s.ConfigPath = strings.TrimSpace(flags["config"])
	} else if strings.TrimSpace(env[EnvConfig]) != "" {
		s.ConfigPath = strings.TrimSpace(env[EnvConfig])
	} else if doc != nil && doc.Paths != nil && doc.Paths.Config != nil && strings.TrimSpace(*doc.Paths.Config) != "" {
		s.ConfigPath = strings.TrimSpace(*doc.Paths.Config)
	} else {
		s.ConfigPath = filepath.Join(s.Home, "config.json")
	}
	if strings.TrimSpace(flags["credentials"]) != "" {
		s.CredentialsPath = strings.TrimSpace(flags["credentials"])
	} else if strings.TrimSpace(env[EnvCredentials]) != "" {
		s.CredentialsPath = strings.TrimSpace(env[EnvCredentials])
	} else if doc != nil && doc.Paths != nil && doc.Paths.Credentials != nil && strings.TrimSpace(*doc.Paths.Credentials) != "" {
		s.CredentialsPath = strings.TrimSpace(*doc.Paths.Credentials)
	} else {
		s.CredentialsPath = filepath.Join(s.Home, "credentials.json")
	}

	if pin != nil {
		s.ListenHost = pin.ListenHost
		s.ListenPort = pin.ListenPort
		s.Home = pin.Home
		s.ConfigPath = pin.ConfigPath
		s.CredentialsPath = pin.CredentialsPath
	}
	if err := validate(&s); err != nil {
		return Settings{}, err
	}
	if err := os.MkdirAll(s.Home, 0o700); err != nil {
		return Settings{}, err
	}
	if err := applyKeys(&s, doc, env, flags); err != nil {
		return Settings{}, err
	}
	return s, nil
}

func applyFile(s *Settings, doc *fileDoc) error {
	if doc == nil {
		return nil
	}
	if doc.Listen != nil {
		if doc.Listen.Host != nil {
			s.ListenHost = strings.TrimSpace(*doc.Listen.Host)
		}
		if doc.Listen.Port != nil {
			s.ListenPort = *doc.Listen.Port
		}
	}
	if doc.OAuth != nil {
		if err := assignString(&s.OAuthBaseURL, doc.OAuth.BaseURL); err != nil {
			return err
		}
		if err := assignString(&s.OAuthClientID, doc.OAuth.ClientID); err != nil {
			return err
		}
		if err := assignString(&s.OAuthScope, doc.OAuth.Scope); err != nil {
			return err
		}
		if err := assignString(&s.OAuthWebOrigin, doc.OAuth.WebOrigin); err != nil {
			return err
		}
		if err := assignDuration(&s.OAuthTimeout, doc.OAuth.Timeout); err != nil {
			return fmt.Errorf("oauth.timeout: %w", err)
		}
		if err := assignDuration(&s.RefreshLeeway, doc.OAuth.RefreshLeeway); err != nil {
			return fmt.Errorf("oauth.refresh_leeway: %w", err)
		}
	}
	if doc.Gateway != nil {
		if err := assignString(&s.GatewayBaseURL, doc.Gateway.BaseURL); err != nil {
			return err
		}
		if err := assignString(&s.UserAgent, doc.Gateway.UserAgent); err != nil {
			return err
		}
		if err := assignDuration(&s.HeaderTimeout, doc.Gateway.HeaderTimeout); err != nil {
			return fmt.Errorf("gateway.header_timeout: %w", err)
		}
		if err := assignDuration(&s.StreamIdleTimeout, doc.Gateway.StreamIdleTimeout); err != nil {
			return fmt.Errorf("gateway.stream_idle_timeout: %w", err)
		}
		if err := assignDuration(&s.StreamMaxLifetime, doc.Gateway.StreamMaxLifetime); err != nil {
			return fmt.Errorf("gateway.stream_max_lifetime: %w", err)
		}
		if err := assignDuration(&s.DialTimeout, doc.Gateway.DialTimeout); err != nil {
			return fmt.Errorf("gateway.dial_timeout: %w", err)
		}
		if doc.Gateway.MaxBodyBytes != nil {
			s.MaxBodyBytes = *doc.Gateway.MaxBodyBytes
		}
		if doc.Gateway.FollowRedirects != nil {
			s.FollowRedirects = *doc.Gateway.FollowRedirects
		}
	}
	if doc.Models != nil {
		if err := assignDuration(&s.ModelsCacheTTL, doc.Models.CacheTTL); err != nil {
			return fmt.Errorf("models.cache_ttl: %w", err)
		}
	}
	if doc.Upstream != nil {
		if err := assignString(&s.ChatMode, doc.Upstream.Chat); err != nil {
			return err
		}
		if err := assignString(&s.ResponsesMode, doc.Upstream.Responses); err != nil {
			return err
		}
		if err := assignString(&s.MessagesMode, doc.Upstream.Messages); err != nil {
			return err
		}
	}
	if doc.Thinking != nil {
		if doc.Thinking.Inject != nil {
			s.ThinkingInject = *doc.Thinking.Inject
		}
		if err := assignString(&s.ThinkingEffort, doc.Thinking.DefaultEffort); err != nil {
			return err
		}
		if doc.Thinking.ClampBudget != nil {
			s.ClampThinkingBudget = *doc.Thinking.ClampBudget
		}
	}
	if doc.Cache != nil {
		if err := assignString(&s.CacheMode, doc.Cache.Mode); err != nil {
			return err
		}
		if err := assignString(&s.CacheTTL, doc.Cache.TTL); err != nil {
			return err
		}
	}
	if doc.Limits != nil && doc.Limits.ApplyOutputCap != nil {
		s.ApplyOutputCap = *doc.Limits.ApplyOutputCap
	}
	if doc.Reload != nil {
		if err := assignDuration(&s.ReloadPollInterval, doc.Reload.PollInterval); err != nil {
			return fmt.Errorf("reload.poll_interval: %w", err)
		}
	}
	if doc.Log != nil {
		if err := assignString(&s.LogLevel, doc.Log.Level); err != nil {
			return err
		}
	}
	return nil
}

func applyEnv(s *Settings, env map[string]string) error {
	if env == nil {
		return nil
	}
	var err error
	if err = assignEnvString(&s.ListenHost, env, EnvHost); err != nil {
		return err
	}
	if v := strings.TrimSpace(env[EnvPort]); v != "" {
		s.ListenPort, err = strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("port: %w", err)
		}
	}
	if err = assignEnvString(&s.OAuthBaseURL, env, EnvOAuthBaseURL); err != nil {
		return err
	}
	if err = assignEnvString(&s.OAuthClientID, env, EnvOAuthClientID); err != nil {
		return err
	}
	if err = assignEnvString(&s.OAuthScope, env, EnvOAuthScope); err != nil {
		return err
	}
	if err = assignEnvString(&s.OAuthWebOrigin, env, EnvOAuthWebOrigin); err != nil {
		return err
	}
	if err = assignEnvDuration(&s.OAuthTimeout, env, EnvOAuthTimeout); err != nil {
		return err
	}
	if err = assignEnvDuration(&s.RefreshLeeway, env, EnvRefreshLeeway); err != nil {
		return err
	}
	if err = assignEnvString(&s.GatewayBaseURL, env, EnvGatewayBaseURL); err != nil {
		return err
	}
	if err = assignEnvString(&s.UserAgent, env, EnvUserAgent); err != nil {
		return err
	}
	if err = assignEnvDuration(&s.HeaderTimeout, env, EnvHeaderTimeout); err != nil {
		return err
	}
	if err = assignEnvDuration(&s.StreamIdleTimeout, env, EnvStreamIdle); err != nil {
		return err
	}
	if err = assignEnvDuration(&s.StreamMaxLifetime, env, EnvStreamMaxLife); err != nil {
		return err
	}
	if err = assignEnvDuration(&s.DialTimeout, env, EnvDialTimeout); err != nil {
		return err
	}
	if v := strings.TrimSpace(env[EnvMaxBodyBytes]); v != "" {
		s.MaxBodyBytes, err = strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("max body bytes: %w", err)
		}
	}
	if v := strings.TrimSpace(env[EnvFollowRedirects]); v != "" {
		s.FollowRedirects, err = parseBool(v)
		if err != nil {
			return fmt.Errorf("follow redirects: %w", err)
		}
	}
	if err = assignEnvDuration(&s.ModelsCacheTTL, env, EnvModelsTTL); err != nil {
		return err
	}
	if err = assignEnvString(&s.ChatMode, env, EnvChatMode); err != nil {
		return err
	}
	if err = assignEnvString(&s.ResponsesMode, env, EnvResponsesMode); err != nil {
		return err
	}
	if err = assignEnvString(&s.MessagesMode, env, EnvMessagesMode); err != nil {
		return err
	}
	if v := strings.TrimSpace(env[EnvThinkingInject]); v != "" {
		s.ThinkingInject, err = parseBool(v)
		if err != nil {
			return fmt.Errorf("thinking inject: %w", err)
		}
	}
	if err = assignEnvString(&s.ThinkingEffort, env, EnvThinkingEffort); err != nil {
		return err
	}
	if v := strings.TrimSpace(env[EnvClampThinking]); v != "" {
		s.ClampThinkingBudget, err = parseBool(v)
		if err != nil {
			return fmt.Errorf("thinking clamp budget: %w", err)
		}
	}
	if err = assignEnvString(&s.CacheMode, env, EnvCacheMode); err != nil {
		return err
	}
	if err = assignEnvString(&s.CacheTTL, env, EnvCacheTTL); err != nil {
		return err
	}
	if v := strings.TrimSpace(env[EnvApplyOutputCap]); v != "" {
		s.ApplyOutputCap, err = parseBool(v)
		if err != nil {
			return fmt.Errorf("apply output cap: %w", err)
		}
	}
	if err = assignEnvDuration(&s.ReloadPollInterval, env, EnvReloadInterval); err != nil {
		return err
	}
	if err = assignEnvString(&s.LogLevel, env, EnvLogLevel); err != nil {
		return err
	}
	return nil
}

func applyFlags(s *Settings, flags map[string]string) error {
	if flags == nil {
		return nil
	}
	if v := strings.TrimSpace(flags["host"]); v != "" {
		s.ListenHost = v
	}
	if v := strings.TrimSpace(flags["port"]); v != "" {
		port, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("port: %w", err)
		}
		s.ListenPort = port
	}
	if v := strings.TrimSpace(flags["clamp-thinking-budget"]); v != "" {
		parsed, err := parseBool(v)
		if err != nil {
			return fmt.Errorf("thinking.clamp_budget: %w", err)
		}
		s.ClampThinkingBudget = parsed
	}
	if v := strings.TrimSpace(flags["cache-mode"]); v != "" {
		s.CacheMode = v
	}
	if v := strings.TrimSpace(flags["cache-ttl"]); v != "" {
		s.CacheTTL = v
	}
	return nil
}

func applyKeys(s *Settings, doc *fileDoc, env, flags map[string]string) error {
	switch {
	case strings.TrimSpace(flags["client-key-file"]) != "":
		key, err := readSecretFile(strings.TrimSpace(flags["client-key-file"]))
		if err != nil {
			return fmt.Errorf("client key file: %w", err)
		}
		if key == "" {
			return fmt.Errorf("client key file is empty")
		}
		s.ClientKey = key
	case strings.TrimSpace(env[EnvClientKey]) != "":
		s.ClientKey = strings.TrimSpace(env[EnvClientKey])
	case doc != nil && doc.Auth != nil && doc.Auth.ClientKey != nil && strings.TrimSpace(*doc.Auth.ClientKey) != "":
		s.ClientKey = strings.TrimSpace(*doc.Auth.ClientKey)
	default:
		key, err := creds.EnsureLocalKey(filepath.Join(s.Home, creds.LocalKeyName))
		if err != nil {
			return err
		}
		s.ClientKey = key
	}

	switch {
	case strings.TrimSpace(flags["admin-key-file"]) != "":
		key, err := readSecretFile(strings.TrimSpace(flags["admin-key-file"]))
		if err != nil {
			return fmt.Errorf("admin key file: %w", err)
		}
		s.AdminKey = key
	case strings.TrimSpace(env[EnvAdminKey]) != "":
		s.AdminKey = strings.TrimSpace(env[EnvAdminKey])
	case doc != nil && doc.Auth != nil && doc.Auth.AdminKey != nil && strings.TrimSpace(*doc.Auth.AdminKey) != "":
		s.AdminKey = strings.TrimSpace(*doc.Auth.AdminKey)
	default:
		key, err := readSecretFile(filepath.Join(s.Home, "admin-key"))
		if err != nil {
			if os.IsNotExist(err) {
				s.AdminKey = ""
				break
			}
			return fmt.Errorf("admin key file: %w", err)
		}
		s.AdminKey = key
	}
	return nil
}

func readSecretFile(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(data)), nil
}

func validate(s *Settings) error {
	switch s.ChatMode {
	case "passthrough", "normalize":
	default:
		return fmt.Errorf("upstream.chat must be passthrough or normalize")
	}
	switch s.ResponsesMode {
	case "convert", "probe":
	default:
		return fmt.Errorf("upstream.responses must be convert or probe")
	}
	switch s.MessagesMode {
	case "convert", "probe":
	default:
		return fmt.Errorf("upstream.messages must be convert or probe")
	}
	switch s.ThinkingEffort {
	case "none", "low", "medium", "high", "xhigh", "max":
	default:
		return fmt.Errorf("thinking.default_effort must be none, low, medium, high, xhigh or max")
	}
	switch s.CacheMode {
	case "off", "auto":
	default:
		return fmt.Errorf("cache.mode must be off or auto")
	}
	switch s.CacheTTL {
	case "5m", "1h":
	default:
		return fmt.Errorf("cache.ttl must be 5m or 1h")
	}
	switch s.LogLevel {
	case "debug", "info", "warn", "error":
	default:
		return fmt.Errorf("log.level must be debug, info, warn or error")
	}
	if s.ListenHost == "" {
		return fmt.Errorf("listen.host is empty")
	}
	if s.ListenPort < 1 || s.ListenPort > 65535 {
		return fmt.Errorf("listen.port is invalid")
	}
	if s.MaxBodyBytes <= 0 {
		return fmt.Errorf("gateway.max_body_bytes must be positive")
	}
	if s.OAuthTimeout <= 0 || s.HeaderTimeout <= 0 || s.DialTimeout <= 0 || s.RefreshLeeway <= 0 || s.ModelsCacheTTL <= 0 {
		return fmt.Errorf("timeouts must be positive")
	}
	if s.StreamIdleTimeout < 0 || s.StreamMaxLifetime < 0 || s.ReloadPollInterval < 0 {
		return fmt.Errorf("timeouts must not be negative")
	}
	return nil
}

func assignString(dst *string, src *string) error {
	if src == nil {
		return nil
	}
	value := strings.TrimSpace(*src)
	if value == "" {
		return nil
	}
	*dst = value
	return nil
}

func assignDuration(dst *time.Duration, src *string) error {
	if src == nil {
		return nil
	}
	value := strings.TrimSpace(*src)
	if value == "" {
		return fmt.Errorf("empty duration")
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return err
	}
	*dst = parsed
	return nil
}

func assignEnvString(dst *string, env map[string]string, key string) error {
	value := strings.TrimSpace(env[key])
	if value == "" {
		return nil
	}
	*dst = value
	return nil
}

func assignEnvDuration(dst *time.Duration, env map[string]string, key string) error {
	value := strings.TrimSpace(env[key])
	if value == "" {
		return nil
	}
	parsed, err := time.ParseDuration(value)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	*dst = parsed
	return nil
}

func parseBool(value string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(value)) {
	case "1", "t", "true", "y", "yes", "on":
		return true, nil
	case "0", "f", "false", "n", "no", "off":
		return false, nil
	default:
		return false, fmt.Errorf("invalid boolean %q", value)
	}
}

func changedFields(prev, next Settings) []string {
	var names []string
	add := func(name string, diff bool) {
		if diff {
			names = append(names, name)
		}
	}
	add("listen.host", prev.ListenHost != next.ListenHost)
	add("listen.port", prev.ListenPort != next.ListenPort)
	add("auth.client_key", prev.ClientKey != next.ClientKey)
	add("auth.admin_key", prev.AdminKey != next.AdminKey)
	add("paths.home", prev.Home != next.Home)
	add("paths.config", prev.ConfigPath != next.ConfigPath)
	add("paths.credentials", prev.CredentialsPath != next.CredentialsPath)
	add("oauth.base_url", prev.OAuthBaseURL != next.OAuthBaseURL)
	add("oauth.client_id", prev.OAuthClientID != next.OAuthClientID)
	add("oauth.scope", prev.OAuthScope != next.OAuthScope)
	add("oauth.web_origin", prev.OAuthWebOrigin != next.OAuthWebOrigin)
	add("oauth.timeout", prev.OAuthTimeout != next.OAuthTimeout)
	add("oauth.refresh_leeway", prev.RefreshLeeway != next.RefreshLeeway)
	add("gateway.base_url", prev.GatewayBaseURL != next.GatewayBaseURL)
	add("gateway.user_agent", prev.UserAgent != next.UserAgent)
	add("gateway.header_timeout", prev.HeaderTimeout != next.HeaderTimeout)
	add("gateway.stream_idle_timeout", prev.StreamIdleTimeout != next.StreamIdleTimeout)
	add("gateway.stream_max_lifetime", prev.StreamMaxLifetime != next.StreamMaxLifetime)
	add("gateway.dial_timeout", prev.DialTimeout != next.DialTimeout)
	add("gateway.max_body_bytes", prev.MaxBodyBytes != next.MaxBodyBytes)
	add("gateway.follow_redirects", prev.FollowRedirects != next.FollowRedirects)
	add("models.cache_ttl", prev.ModelsCacheTTL != next.ModelsCacheTTL)
	add("upstream.chat", prev.ChatMode != next.ChatMode)
	add("upstream.responses", prev.ResponsesMode != next.ResponsesMode)
	add("upstream.messages", prev.MessagesMode != next.MessagesMode)
	add("thinking.inject", prev.ThinkingInject != next.ThinkingInject)
	add("thinking.default_effort", prev.ThinkingEffort != next.ThinkingEffort)
	add("thinking.clamp_budget", prev.ClampThinkingBudget != next.ClampThinkingBudget)
	add("cache.mode", prev.CacheMode != next.CacheMode)
	add("cache.ttl", prev.CacheTTL != next.CacheTTL)
	add("limits.apply_output_cap", prev.ApplyOutputCap != next.ApplyOutputCap)
	add("reload.poll_interval", prev.ReloadPollInterval != next.ReloadPollInterval)
	add("log.level", prev.LogLevel != next.LogLevel)
	return names
}

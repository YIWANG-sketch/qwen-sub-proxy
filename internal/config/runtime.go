package config

import (
	"context"
	"log"
	"os"
	"sync"
	"sync/atomic"
	"time"
)

// LoadInputs supplies the environment and the flags that were explicitly
// present on the command line. Flags win over Env, which wins over the file.
type LoadInputs struct {
	Env    map[string]string
	Flags  map[string]string
	Logger *log.Logger
}

// Runtime holds the active configuration snapshot. Listen address, home and
// credential paths stay at the values captured during Load. Every other
// field follows the file, the environment and the original flags.
type Runtime struct {
	mu       sync.Mutex
	path     string
	env      map[string]string
	flags    map[string]string
	bound    frozenPaths
	ready    bool
	current  atomic.Pointer[Settings]
	desired  atomic.Pointer[Settings]
	logger   *log.Logger
	lastMod  time.Time
	lastSize int64
	hasStat  bool
}

// Load reads the process environment and builds a runtime.
func Load(flags map[string]string, logger *log.Logger) (*Runtime, error) {
	return LoadFrom(LoadInputs{Env: EnvironMap(), Flags: flags, Logger: logger})
}

// LoadFrom builds a runtime from an explicit environment. Tests use it so
// they do not observe the developer machine.
func LoadFrom(in LoadInputs) (*Runtime, error) {
	logger := in.Logger
	if logger == nil {
		logger = log.New(os.Stderr, "", log.LstdFlags)
	}
	env := cloneMap(in.Env)
	flags := cloneMap(in.Flags)
	path, err := discoverConfigPath(env, flags)
	if err != nil {
		return nil, err
	}
	rt := &Runtime{path: path, env: env, flags: flags, logger: logger}
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if err := rt.rebuild(); err != nil {
		return nil, err
	}
	rt.noteStat()
	return rt, nil
}

// Current returns a copy of the settings that are in effect.
func (rt *Runtime) Current() Settings {
	if rt == nil {
		return builtinDefaults()
	}
	loaded := rt.current.Load()
	if loaded == nil {
		return builtinDefaults()
	}
	return *loaded
}

// ConfigPath returns the file this runtime reads. It does not change after
// Load, even if a later file would prefer a different path.
func (rt *Runtime) ConfigPath() string { return rt.path }

// RestartRequired lists settings that differ from the running process and
// need a restart. The names match the config file.
func (rt *Runtime) RestartRequired() []string {
	desired := rt.desired.Load()
	if desired == nil || !rt.ready {
		return []string{}
	}
	var out []string
	if desired.ListenHost != rt.bound.ListenHost {
		out = append(out, "listen.host")
	}
	if desired.ListenPort != rt.bound.ListenPort {
		out = append(out, "listen.port")
	}
	if desired.Home != rt.bound.Home {
		out = append(out, "paths.home")
	}
	if desired.ConfigPath != rt.bound.ConfigPath {
		out = append(out, "paths.config")
	}
	if desired.CredentialsPath != rt.bound.CredentialsPath {
		out = append(out, "paths.credentials")
	}
	if out == nil {
		return []string{}
	}
	return out
}

// PublicView returns the redacted effective configuration.
func (rt *Runtime) PublicView() PublicView {
	return rt.Current().Redacted(rt.RestartRequired())
}

// Reload rereads the file. When rereadEnv is set, the process environment
// is sampled again. Flags passed at startup still win.
func (rt *Runtime) Reload(rereadEnv bool) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	if rereadEnv {
		rt.env = EnvironMap()
	}
	if err := rt.rebuild(); err != nil {
		rt.logger.Printf("config reload failed: invalid configuration")
		return err
	}
	rt.noteStat()
	return nil
}

// Poll reloads the file when its modification time or size changed.
func (rt *Runtime) Poll() error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	info, err := os.Stat(rt.path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if rt.hasStat && info.ModTime().Equal(rt.lastMod) && info.Size() == rt.lastSize {
		return nil
	}
	if err := rt.rebuild(); err != nil {
		rt.noteStatLocked(info.ModTime(), info.Size())
		rt.logger.Printf("config reload failed: invalid configuration")
		return err
	}
	rt.noteStatLocked(info.ModTime(), info.Size())
	return nil
}

// Watch polls the file until ctx is cancelled. The interval is the current
// reload.poll_interval, or two seconds when that value is zero.
func (rt *Runtime) Watch(ctx context.Context) {
	for {
		interval := rt.Current().ReloadPollInterval
		if interval <= 0 {
			interval = 2 * time.Second
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
			_ = rt.Poll()
		}
	}
}

// ReplaceFile atomically replaces config.json. An empty client_key or
// admin_key keeps the previous file value. Flags and the environment are
// applied again after the write.
func (rt *Runtime) ReplaceFile(body []byte) error {
	rt.mu.Lock()
	defer rt.mu.Unlock()
	next, err := parseFile(body)
	if err != nil {
		return errConfigInvalid
	}
	previous, err := readOptionalFile(rt.path)
	if err != nil {
		return errConfigInvalid
	}
	preserveEmptySecrets(next, previous)
	pin := rt.bound
	if _, err := assemble(next, rt.env, rt.flags, &pin); err != nil {
		return err
	}
	data, err := marshalDoc(next)
	if err != nil {
		return err
	}
	if err := writeAtomic(rt.path, data); err != nil {
		return err
	}
	if err := rt.rebuild(); err != nil {
		rt.logger.Printf("config reload failed: invalid configuration")
		return err
	}
	rt.noteStat()
	return nil
}

func (rt *Runtime) rebuild() error {
	doc, err := readOptionalFile(rt.path)
	if err != nil {
		return err
	}
	desired, err := assemble(doc, rt.env, rt.flags, nil)
	if err != nil {
		return err
	}
	var pin *frozenPaths
	if rt.ready {
		pin = &rt.bound
	}
	effective, err := assemble(doc, rt.env, rt.flags, pin)
	if err != nil {
		return err
	}
	// The process keeps reading the file it opened. A different path in the
	// file is reported as restart-required and is not followed live.
	effective.ConfigPath = rt.path
	if RejectsUserAgent(effective.UserAgent) || RejectsUserAgent(desired.UserAgent) {
		rt.logger.Printf("config: rejected user agent, keeping the previous value")
		if cur := rt.current.Load(); cur != nil && !RejectsUserAgent(cur.UserAgent) {
			effective.UserAgent = cur.UserAgent
		} else {
			effective.UserAgent = UserAgent()
		}
	}
	if effective.AdminKey != "" && effective.AdminKey == effective.ClientKey {
		rt.logger.Printf("config: admin key matches client key, admin API disabled")
		effective.AdminKey = ""
	}
	if !rt.ready {
		rt.bound = frozenPaths{
			ListenHost:      effective.ListenHost,
			ListenPort:      effective.ListenPort,
			Home:            effective.Home,
			ConfigPath:      rt.path,
			CredentialsPath: effective.CredentialsPath,
		}
		rt.ready = true
	}
	prev := rt.current.Load()
	rt.current.Store(&effective)
	rt.desired.Store(&desired)
	if prev != nil {
		names := changedFields(*prev, effective)
		if len(names) == 0 {
			rt.logger.Printf("config reloaded")
		} else {
			rt.logger.Printf("config reloaded: %s", joinFields(names))
		}
	}
	return nil
}

func (rt *Runtime) noteStat() {
	info, err := os.Stat(rt.path)
	if err != nil {
		rt.hasStat = false
		return
	}
	rt.noteStatLocked(info.ModTime(), info.Size())
}

func (rt *Runtime) noteStatLocked(mod time.Time, size int64) {
	rt.lastMod = mod
	rt.lastSize = size
	rt.hasStat = true
}

func preserveEmptySecrets(next, previous *fileDoc) {
	if next == nil || next.Auth == nil || previous == nil || previous.Auth == nil {
		return
	}
	if next.Auth.ClientKey != nil && *next.Auth.ClientKey == "" && previous.Auth.ClientKey != nil {
		kept := *previous.Auth.ClientKey
		next.Auth.ClientKey = &kept
	}
	if next.Auth.AdminKey != nil && *next.Auth.AdminKey == "" && previous.Auth.AdminKey != nil {
		kept := *previous.Auth.AdminKey
		next.Auth.AdminKey = &kept
	}
}

func cloneMap(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for key, value := range in {
		out[key] = value
	}
	return out
}

// EnvironMap copies the process environment. Values are not logged.
func EnvironMap() map[string]string {
	out := make(map[string]string)
	for _, entry := range os.Environ() {
		key, value, ok := splitEnv(entry)
		if !ok {
			continue
		}
		out[key] = value
	}
	return out
}

func splitEnv(entry string) (string, string, bool) {
	for i := 0; i < len(entry); i++ {
		if entry[i] == '=' {
			return entry[:i], entry[i+1:], true
		}
	}
	return "", "", false
}

func joinFields(names []string) string {
	out := ""
	for i, name := range names {
		if i > 0 {
			out += ","
		}
		out += name
	}
	return out
}

// errConfigInvalid is returned to admin clients. The log line stays generic
// so a broken file is not copied into the service log.
var errConfigInvalid = errString("config: invalid JSON")

type errString string

func (e errString) Error() string { return string(e) }

package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// fileDoc is the on-disk JSON document. Pointers distinguish omitted fields
// from explicit zero values. Unknown fields are rejected.
type fileDoc struct {
	Listen *struct {
		Host *string `json:"host"`
		Port *int    `json:"port"`
	} `json:"listen"`
	Auth *struct {
		ClientKey *string `json:"client_key"`
		AdminKey  *string `json:"admin_key"`
	} `json:"auth"`
	Paths *struct {
		Home        *string `json:"home"`
		Config      *string `json:"config"`
		Credentials *string `json:"credentials"`
	} `json:"paths"`
	OAuth *struct {
		BaseURL       *string `json:"base_url"`
		ClientID      *string `json:"client_id"`
		Scope         *string `json:"scope"`
		WebOrigin     *string `json:"web_origin"`
		Timeout       *string `json:"timeout"`
		RefreshLeeway *string `json:"refresh_leeway"`
	} `json:"oauth"`
	Gateway *struct {
		BaseURL           *string `json:"base_url"`
		UserAgent         *string `json:"user_agent"`
		HeaderTimeout     *string `json:"header_timeout"`
		StreamIdleTimeout *string `json:"stream_idle_timeout"`
		StreamMaxLifetime *string `json:"stream_max_lifetime"`
		DialTimeout       *string `json:"dial_timeout"`
		MaxBodyBytes      *int64  `json:"max_body_bytes"`
		FollowRedirects   *bool   `json:"follow_redirects"`
	} `json:"gateway"`
	Models *struct {
		CacheTTL *string `json:"cache_ttl"`
	} `json:"models"`
	Upstream *struct {
		Chat      *string `json:"chat"`
		Responses *string `json:"responses"`
		Messages  *string `json:"messages"`
	} `json:"upstream"`
	Thinking *struct {
		Inject        *bool   `json:"inject"`
		DefaultEffort *string `json:"default_effort"`
		ClampBudget   *bool   `json:"clamp_budget"`
	} `json:"thinking"`
	Cache *struct {
		Mode *string `json:"mode"`
		TTL  *string `json:"ttl"`
	} `json:"cache"`
	Limits *struct {
		ApplyOutputCap *bool `json:"apply_output_cap"`
	} `json:"limits"`
	Reload *struct {
		PollInterval *string `json:"poll_interval"`
	} `json:"reload"`
	Log *struct {
		Level *string `json:"level"`
	} `json:"log"`
}

func parseFile(data []byte) (*fileDoc, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var doc fileDoc
	if err := dec.Decode(&doc); err != nil {
		return nil, err
	}
	return &doc, nil
}

func readOptionalFile(path string) (*fileDoc, error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, nil
	}
	doc, err := parseFile(data)
	if err != nil {
		return nil, fmt.Errorf("config: invalid JSON")
	}
	return doc, nil
}

// writeAtomic replaces path with data using a temp file, fsync and rename.
// The file mode is 0600 and the parent directory is 0700.
func writeAtomic(path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".config-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmpName, path)
}

func marshalDoc(doc *fileDoc) ([]byte, error) {
	data, err := json.MarshalIndent(doc, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(data, '\n'), nil
}

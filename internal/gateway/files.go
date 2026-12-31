// SPDX-License-Identifier: GPL-3.0-or-later

package gateway

import (
	"bufio"
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v4"
)

const nativeDefault = "# Native LiteLLM configuration. Add routes directly here.\nmodel_list: []\ngeneral_settings:\n  master_key: os.environ/LITELLM_MASTER_KEY\n"

const composeDefault = `# runtime/config is generated staging; edit litellm-config.yaml in this root.
services:
  db:
    image: postgres:16.4-bookworm@sha256:e62fbf9d3e2b49816a32c400ed2dba83e3b361e6833e624024309c35d334b412
    environment:
      POSTGRES_DB: litellm
      POSTGRES_USER: litellm
      POSTGRES_PASSWORD: ${POSTGRES_PASSWORD:?required}
    volumes:
      - postgres_data:/var/lib/postgresql/data
    healthcheck:
      test: [CMD-SHELL, "pg_isready -U litellm -d litellm"]
      interval: 2s
      timeout: 3s
      retries: 30
  litellm:
    image: ghcr.io/berriai/litellm:v1.105.1@sha256:b7b9e2c306343721802253d0dd9436b9634a2eb4e14da7c7cf06c5c7b7530802
    command: ["--config", "/etc/lilac/config/litellm-config.yaml", "--port", "4000"]
    env_file: .env
    environment:
      DATABASE_URL: postgresql://litellm:${POSTGRES_PASSWORD:?required}@db:5432/litellm
      LITELLM_MASTER_KEY: ${LITELLM_MASTER_KEY:?required}
      LITELLM_SALT_KEY: ${LITELLM_SALT_KEY:?required}
    ports:
      - "127.0.0.1:${LITELLM_PORT:-4000}:4000"
    volumes:
      - ./runtime/config:/etc/lilac/config:ro
    depends_on:
      db:
        condition: service_healthy
volumes:
  postgres_data:
`

type InitOptions struct {
	Port           int
	LiteLLMConfig  string
	AnthropicModel string
	DryRun         bool
}
type Report struct {
	Action string   `json:"action"`
	DryRun bool     `json:"dry_run"`
	Files  []string `json:"files,omitempty"`
	Steps  []string `json:"steps,omitempty"`
	Ready  bool     `json:"ready"`
}

// ValidateNative checks syntax and duplicate mapping keys without imposing a native schema.
// Alias nodes are left intact; repeated model_name values are valid list entries.
func ValidateNative(data []byte) error {
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var n yaml.Node
	if dec.Decode(&n) != nil || len(n.Content) == 0 {
		return errors.New("invalid native YAML")
	}
	var extra yaml.Node
	if dec.Decode(&extra) != io.EOF {
		return errors.New("native YAML must contain one document")
	}
	var visit func(*yaml.Node) error
	visit = func(n *yaml.Node) error {
		if n.Kind == yaml.MappingNode {
			seen := map[string]bool{}
			for i := 0; i < len(n.Content); i += 2 {
				k := n.Content[i]
				if k.Kind != yaml.ScalarNode {
					return errors.New("unsupported complex YAML mapping key")
				}
				key := k.Tag + ":" + k.Value
				if seen[key] {
					return errors.New("duplicate YAML mapping key")
				}
				seen[key] = true
			}
		}
		for _, child := range n.Content {
			if err := visit(child); err != nil {
				return err
			}
		}
		return nil
	}
	return visit(&n)
}

// safePath rejects symlinks in every existing component, including the root.
func safePath(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return errors.New("invalid gateway path")
	}
	for p := abs; ; p = filepath.Dir(p) {
		st, err := os.Lstat(p)
		if err != nil && !os.IsNotExist(err) {
			return errors.New("cannot inspect gateway path")
		}
		if err == nil && st.Mode()&os.ModeSymlink != 0 {
			return errors.New("gateway paths must not be symbolic links")
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return nil
}

func readSafe(path string) ([]byte, error) {
	if err := safePath(path); err != nil {
		return nil, err
	}
	st, err := os.Lstat(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, os.ErrNotExist
		}
		return nil, errors.New("cannot inspect gateway file")
	}
	if !st.Mode().IsRegular() || st.Mode().Perm()&0022 != 0 {
		return nil, errors.New("unsafe gateway file type or writable permissions")
	}
	if st.Size() > 8*1024*1024 {
		return nil, errors.New("gateway file is too large")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.New("cannot read gateway file")
	}
	return b, nil
}

// ReadConfigFile reads one bounded, non-symlink gateway/configuration file.
func ReadConfigFile(path string) ([]byte, error) { return readSafe(path) }

// InspectEnvironment validates the same literal file as activation, returning
// only safe control-plane metadata, never credentials.
func InspectEnvironment(dir string) (project string, identity bool, err error) {
	env, err := environment(dir)
	if err != nil {
		return "", false, err
	}
	project = env["COMPOSE_PROJECT_NAME"]
	if !projectName.MatchString(project) {
		return "", false, errors.New("invalid or missing Compose project name")
	}
	return project, env["LILAC_ROOT_ID"] != "", nil
}

func secureDir(dir string) error {
	if err := safePath(dir); err != nil {
		return err
	}
	if st, err := os.Stat(dir); err == nil {
		if !st.IsDir() || st.Mode().Perm()&0022 != 0 {
			return errors.New("unsafe gateway directory")
		}
		return nil
	} else if !os.IsNotExist(err) {
		return errors.New("cannot inspect gateway directory")
	}
	if err := secureDir(filepath.Dir(dir)); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0700); err != nil {
		return errors.New("cannot create gateway directory")
	}
	return nil
}

func Init(dir string, opts InitOptions) (Report, error) {
	r := Report{Action: "init", DryRun: opts.DryRun}
	if opts.AnthropicModel != "" && (opts.LiteLLMConfig != "" || !anthropicID.MatchString(opts.AnthropicModel)) {
		return r, errors.New("use one Anthropic model ID without a provider prefix, or supply a native configuration")
	}
	if opts.Port == 0 {
		opts.Port = 4000
	}
	if opts.Port < 1 || opts.Port > 65535 {
		return r, errors.New("port must be between 1 and 65535")
	}
	if err := safePath(dir); err != nil {
		return r, err
	}
	contents := map[string][]byte{}
	for _, name := range []string{"litellm-config.yaml", "docker-compose.yml", ".env"} {
		b, err := readSafe(filepath.Join(dir, name))
		if err == nil {
			if name == "litellm-config.yaml" && opts.AnthropicModel != "" {
				r.Steps = append(r.Steps, "Kept existing litellm-config.yaml; --anthropic-model only seeds a missing config.")
			}
			if name == ".env" {
				_, err = parseEnv(b)
			} else {
				err = ValidateNative(b)
			}
			if err != nil {
				return r, err
			}
			continue
		}
		if !errors.Is(err, os.ErrNotExist) {
			return r, err
		}
		r.Files = append(r.Files, name)
		switch name {
		case "litellm-config.yaml":
			b = []byte(nativeDefault)
			if id := opts.AnthropicModel; id != "" {
				r.Steps = append(r.Steps, "Set ANTHROPIC_API_KEY in the gateway .env before starting LiteLLM.")
				b = []byte(strings.Replace(nativeDefault, "model_list: []", fmt.Sprintf("model_list:\n  - model_name: %s\n    litellm_params:\n      model: anthropic/%s\n      api_key: os.environ/ANTHROPIC_API_KEY", id, id), 1))
			}
			if opts.LiteLLMConfig != "" {
				b, err = readSafe(opts.LiteLLMConfig)
				if err != nil {
					return r, errors.New("cannot read supplied native config")
				}
			}
			if err = ValidateNative(b); err != nil {
				return r, err
			}
			contents[name] = b
		case "docker-compose.yml":
			contents[name] = []byte(composeDefault)
		}
	}
	if opts.DryRun || len(r.Files) == 0 {
		return r, nil
	}
	if contains(r.Files, ".env") {
		values := make([]string, 4)
		for i := range values {
			b := make([]byte, 32)
			if _, err := rand.Read(b); err != nil {
				return r, errors.New("generate gateway credentials failed")
			}
			values[i] = hex.EncodeToString(b)
		}
		contents[".env"] = []byte(fmt.Sprintf("# Root identity is non-secret; keep it stable to retain Compose volumes.\nLILAC_ROOT_ID=%s\nCOMPOSE_PROJECT_NAME=lilac-%s\nLITELLM_MASTER_KEY=sk-%s\nLITELLM_SALT_KEY=%s\nPOSTGRES_PASSWORD=%s\nLITELLM_PORT=%d\n", values[0], values[0], values[1], values[2], values[3], opts.Port))
	}
	if err := secureDir(dir); err != nil {
		return r, err
	}
	for _, name := range r.Files {
		f, err := os.OpenFile(filepath.Join(dir, name), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return r, errors.New("create gateway file failed; existing files were preserved")
		}
		_, err = f.Write(contents[name])
		closeErr := f.Close()
		if err != nil || closeErr != nil {
			return r, errors.New("write gateway file failed")
		}
	}
	return r, nil
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func parseEnv(b []byte) (map[string]string, error) {
	out := map[string]string{}
	s := bufio.NewScanner(bytes.NewReader(b))
	s.Buffer(make([]byte, 4096), 8*1024*1024)
	for s.Scan() {
		line := strings.TrimSpace(s.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		k = strings.TrimSpace(k)
		v = strings.TrimSpace(v)
		if !ok || !envName.MatchString(k) {
			return nil, errors.New("invalid gateway environment file")
		}
		if _, ok := out[k]; ok {
			return nil, errors.New("duplicate gateway environment variable")
		}
		if strings.HasPrefix(v, "\"") || strings.HasPrefix(v, "'") {
			if len(v) < 2 || v[len(v)-1] != v[0] {
				return nil, errors.New("invalid quoted gateway environment value")
			}
			v = v[1 : len(v)-1]
		} else if i := strings.Index(v, " #"); i >= 0 {
			v = strings.TrimSpace(v[:i])
		}
		out[k] = v
	}
	if s.Err() != nil {
		return nil, errors.New("invalid gateway environment file")
	}
	return out, nil
}

func environment(dir string) (map[string]string, error) {
	b, err := readSafe(filepath.Join(dir, ".env"))
	if err != nil {
		return nil, err
	}
	return parseEnv(b)
}
func MasterKey(dir string) (string, error) {
	if v := os.Getenv("LITELLM_MASTER_KEY"); v != "" {
		return v, nil
	}
	env, err := environment(dir)
	if err != nil {
		return "", err
	}
	if env["LITELLM_MASTER_KEY"] == "" {
		return "", errors.New("gateway master key is missing")
	}
	return env["LITELLM_MASTER_KEY"], nil
}
func URL(dir string) (string, error) {
	env, err := environment(dir)
	if err != nil {
		return "", err
	}
	v := env["LITELLM_PORT"]
	if override := os.Getenv("LITELLM_PORT"); override != "" {
		v = override
	}
	if v == "" {
		v = "4000"
	}
	p, err := strconv.Atoi(v)
	if err != nil || p < 1 || p > 65535 {
		return "", errors.New("invalid gateway port")
	}
	return fmt.Sprintf("http://127.0.0.1:%d", p), nil
}

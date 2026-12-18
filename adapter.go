package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const maxResult = 1 << 20

var ident = regexp.MustCompile("^[A-Za-z][A-Za-z0-9_]{0,54}$")
var slot = regexp.MustCompile(`\{([A-Za-z][A-Za-z0-9_]*)\}`)

type Definition struct {
	Name         string         `yaml:"name"`
	Description  string         `yaml:"description"`
	Input        map[string]any `yaml:"input"`
	Argv         []string       `yaml:"argv,omitempty"`
	Get          string         `yaml:"get,omitempty"`
	ErrorPattern string         `yaml:"error_pattern,omitempty"`
	AuthEnv      string         `yaml:"auth_env,omitempty"`
}

func endpoint(address string) error {
	u, e := url.Parse(address)
	if e != nil || u.Hostname() == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Fragment != "" || u.RawQuery != "" || u.ForceQuery {
		return errors.New("expected a fixed HTTP(S) URL without query, credentials or fragment")
	}
	return nil
}

func (d Definition) compile(prefix string) (Operation, error) {
	var op Operation
	if !ident.MatchString(d.Name) || strings.TrimSpace(d.Description) == "" || (len(d.Argv) == 0) == (d.Get == "") {
		return op, errors.New("expected name, description and one of argv/get")
	}
	props, ok := d.Input["properties"].(map[string]any)
	if d.Input["type"] != "object" || !ok || d.Input["additionalProperties"] != false {
		return op, errors.New("expected a closed object input with properties")
	}
	for k, v := range props {
		p, _ := v.(map[string]any)
		if !ident.MatchString(k) {
			return op, errors.New("invalid input name")
		}
		switch p["type"] {
		case "string", "boolean", "integer", "number":
		default:
			return op, errors.New("expected scalar input properties")
		}
	}
	raw, e := json.Marshal(d.Input)
	var schema jsonschema.Schema
	if e != nil || json.Unmarshal(raw, &schema) != nil {
		return op, errors.New("invalid schema")
	}
	validator, e := schema.Resolve(nil)
	if e != nil {
		return op, errors.New("unsupported schema")
	}
	var errorPattern *regexp.Regexp
	if d.ErrorPattern != "" {
		errorPattern, e = regexp.Compile(d.ErrorPattern)
		if e != nil || d.Get != "" {
			return op, errors.New("expected a valid CLI error pattern")
		}
	}
	if d.Get != "" {
		if e = endpoint(d.Get); e != nil {
			return op, e
		}
		if d.AuthEnv != "" && !ident.MatchString(d.AuthEnv) {
			return op, errors.New("invalid auth_env")
		}
	} else {
		if d.Argv[0] == "" || strings.ContainsAny(d.Argv[0], "{}") || d.AuthEnv != "" {
			return op, errors.New("expected fixed executable without HTTP auth")
		}
		used := map[string]bool{}
		for _, s := range d.Argv[1:] {
			if strings.ContainsAny(slot.ReplaceAllString(s, ""), "{}") {
				return op, errors.New("bad argv template")
			}
			for _, m := range slot.FindAllStringSubmatch(s, -1) {
				used[m[1]] = true
			}
		}
		for _, k := range schema.Required {
			if !used[k] {
				return op, errors.New("missing argv placeholder")
			}
		}
		if len(used) != len(props) || len(used) != len(schema.Required) {
			return op, errors.New("all CLI parameters must be required and bound")
		}
		for k := range used {
			if props[k] == nil {
				return op, errors.New("unknown argv placeholder")
			}
		}
	}
	op.Spec = &mcp.Tool{Name: prefix + "_" + d.Name, Description: d.Description, InputSchema: d.Input}
	op.Invoke = func(ctx context.Context, raw json.RawMessage) (*mcp.CallToolResult, error) {
		ctx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		if len(raw) == 0 {
			raw = json.RawMessage("{}")
		}
		var args map[string]any
		if json.Unmarshal(raw, &args) != nil || args == nil || validator.Validate(args) != nil {
			return nil, errors.New("invalid arguments")
		}
		var out string
		var err error
		if d.Get != "" {
			out, err = d.fetch(ctx, args)
		} else {
			out, err = d.execute(ctx, args)
		}
		if err != nil {
			return nil, err
		}
		if errorPattern != nil && errorPattern.MatchString(out) {
			return nil, errors.New("command reported an error")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: out}}}, nil
	}
	return op, nil
}

var restClient = &http.Client{Timeout: defaultTimeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}

func (d Definition) fetch(ctx context.Context, args map[string]any) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, d.Get, nil)
	if err != nil {
		return "", errors.New("bad URL")
	}
	q := url.Values{}
	for k, v := range args {
		q.Set(k, fmt.Sprint(v))
	}
	req.URL.RawQuery = q.Encode()
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", "tool-gateway/1.0")
	if d.AuthEnv != "" {
		key := os.Getenv(d.AuthEnv)
		if key == "" {
			return "", errors.New("missing upstream credential")
		}
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := restClient.Do(req)
	if err != nil {
		return "", errors.New("HTTP request failed")
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP status %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxResult+1))
	if err != nil || len(b) > maxResult || !json.Valid(b) {
		return "", errors.New("invalid or oversized JSON")
	}
	return string(b), nil
}

type limitedOutput struct{ Buffer bytes.Buffer }

func (w *limitedOutput) Write(p []byte) (int, error) {
	if len(p)+w.Buffer.Len() > maxResult {
		return 0, errors.New("command output too large")
	}
	return w.Buffer.Write(p)
}

func (d Definition) execute(ctx context.Context, args map[string]any) (string, error) {
	argv := make([]string, 0, len(d.Argv)-1)
	for _, s := range d.Argv[1:] {
		value := slot.ReplaceAllStringFunc(s, func(key string) string { return fmt.Sprint(args[key[1:len(key)-1]]) })
		if value != s && strings.HasPrefix(value, "-") {
			return "", errors.New("dynamic option denied")
		}
		argv = append(argv, value)
	}
	cmd := exec.CommandContext(ctx, d.Argv[0], argv...)
	cmd.Env = commandEnv()
	cmd.WaitDelay = time.Second
	var out limitedOutput
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return "", errors.New("command failed")
	}
	return strings.TrimSuffix(out.Buffer.String(), "\n"), nil
}

func commandEnv() []string {
	env := []string{}
	for _, k := range []string{"HOME", "PATH", "LANG", "TMPDIR", "USER", "XDG_CONFIG_HOME", "XDG_RUNTIME_DIR"} {
		if v, ok := os.LookupEnv(k); ok {
			env = append(env, k+"="+v)
		}
	}
	return env
}

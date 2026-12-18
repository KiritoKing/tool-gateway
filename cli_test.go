package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func executeGatewayCLI(t *testing.T, args ...string) (string, string, error) {
	t.Helper()
	root := newGatewayCommand()
	var stdout, stderr bytes.Buffer
	root.SetOut(&stdout)
	root.SetErr(&stderr)
	root.SetArgs(normalizeGatewayArgs(root, args))
	err := root.Execute()
	return stdout.String(), stderr.String(), err
}

func writeCLIFixture(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
}

func cliFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "gateway.yaml")
	writeCLIFixture(t, path, `accounts:
  - name: reader
    token_env: CLI_TEST_ACCOUNT
    allow: [demo_count, demo_fetch, sleepy_read]
plugins: [demo.yaml, sleepy.yaml]
disabled: [sleepy]
`)
	writeCLIFixture(t, filepath.Join(dir, "demo.yaml"), `name: demo
login: synthetic-private-login-instructions
login_argv: [printf, synthetic-login-output]
health: {tool: count, match: "^42$"}
tools:
  - name: count
    description: synthetic-private-description
    argv: [printf, "42"]
    input: {type: object, properties: {}, additionalProperties: false}
  - name: fetch
    description: synthetic-private-description
    get: https://synthetic-private.invalid/data
    auth_env: CLI_TEST_GET_TOKEN
    input:
      type: object
      properties: {query: {type: string, default: synthetic-private-default}}
      additionalProperties: false
`)
	writeCLIFixture(t, filepath.Join(dir, "sleepy.yaml"), `name: sleepy
login: synthetic-private-sleepy-login
login_argv: [printf, disabled-login-executed]
mcp:
  url: https://never-contact.invalid/mcp
  auth_env: CLI_TEST_DISABLED_REMOTE
  tools: {remote_read: read}
`)
	t.Setenv("CLI_TEST_ACCOUNT", "synthetic-private-account-token")
	t.Setenv("CLI_TEST_GET_TOKEN", "synthetic-private-upstream-token")
	t.Setenv("CLI_TEST_DISABLED_REMOTE", "")
	return path
}

func TestCLIHelpVersionAndUnknownSubcommand(t *testing.T) {
	for _, args := range [][]string{nil, {"help"}, {"--help"}, {"validate", "--help"}, {"completion", "bash"}} {
		out, stderr, err := executeGatewayCLI(t, args...)
		if err != nil || out == "" || stderr != "" {
			t.Fatalf("help/completion %v failed: out=%q stderr=%q err=%v", args, out, stderr, err)
		}
	}
	for _, group := range []string{"plugin", "account", "import", "auth", "tool"} {
		out, stderr, err := executeGatewayCLI(t, group)
		if err != nil || !strings.Contains(out, "Available Commands:") || stderr != "" {
			t.Fatalf("bare group %s did not display help: %v", group, err)
		}
		out, stderr, err = executeGatewayCLI(t, group, "invalid")
		if err == nil || out != "" || stderr != "" {
			t.Fatalf("unknown subcommand %s accepted or printed duplicate error: out=%q stderr=%q err=%v", group, out, stderr, err)
		}
	}
	help, _, err := executeGatewayCLI(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, legacy := range []string{"list", "login", "status", "import-openapi"} {
		if strings.Contains(help, "\n  "+legacy+" ") {
			t.Fatalf("legacy command visible in root help: %s", legacy)
		}
		out, _, err := executeGatewayCLI(t, legacy, "--help")
		if err != nil || !strings.Contains(out, "gateway "+legacy) {
			t.Fatalf("legacy help failed: %s: %v", legacy, err)
		}
	}
	for _, args := range [][]string{{"version"}, {"--version"}} {
		out, stderr, err := executeGatewayCLI(t, args...)
		if err != nil || out != gatewayVersion+"\n" || stderr != "" {
			t.Fatalf("unexpected version response: %q, %q, %v", out, stderr, err)
		}
	}
	for _, args := range [][]string{{"plugin", "disable", "--help"}, {"account", "grant", "--help"}, {"import", "mcp", "--help"}} {
		if out, _, err := executeGatewayCLI(t, args...); err != nil || !strings.Contains(out, "Usage:") {
			t.Fatalf("management command unavailable: %v: %v", args, err)
		}
	}
	if err := run(nil); err != nil {
		t.Fatalf("run(nil) consumed process arguments: %v", err)
	}
}

func TestCLILegacyNormalization(t *testing.T) {
	root := newGatewayCommand()
	for _, tc := range []struct{ args, want []string }{
		{[]string{"list", "-config", "-plugin", "-plugin=demo"}, []string{"list", "--config", "-plugin", "--plugin=demo"}},
		{[]string{"import-openapi", "-file=-name", "-name", "-operation", "-operation", "read"}, []string{"import-openapi", "--file=-name", "--name", "-operation", "--operation", "read"}},
		{[]string{"auth", "login", "demo", "-run=false"}, []string{"auth", "login", "demo", "--run=false"}},
		{[]string{"account", "create", "reader", "--token-env", "-config"}, []string{"account", "create", "reader", "--token-env", "-config"}},
		{[]string{"import", "openapi", "--name", "demo", "--operation", "read", "--", "-file"}, []string{"import", "openapi", "--name", "demo", "--operation", "read", "--", "-file"}},
	} {
		before := append([]string{}, tc.args...)
		if got := normalizeGatewayArgs(root, tc.args); !reflect.DeepEqual(got, tc.want) {
			t.Errorf("normalization: got %v, want %v", got, tc.want)
		}
		if !reflect.DeepEqual(before, tc.args) {
			t.Fatal("normalization mutated caller arguments")
		}
	}
	if got := normalizeGatewayArgs(root, nil); got == nil || len(got) != 0 {
		t.Fatal("empty arguments must be non-nil")
	}
}

func TestCLIReadOnlyOutputAndFilter(t *testing.T) {
	path := cliFixture(t)
	for _, args := range [][]string{
		{"--config", path, "plugin", "list", "--json"},
		{"plugin", "--config", path, "inspect", "sleepy", "--json"},
		{"plugin", "list", "--config", path, "--json"},
		{"tool", "list", "--json", "--config", path},
		{"tool", "inspect", "demo_fetch", "--config", path, "--json"},
		{"account", "list", "--config", path, "--json"},
		{"validate", "-config", path, "--json"},
		{"status", "-config", path, "--json"},
		{"auth", "status", "sleepy", "--config", path, "--json"},
		{"doctor", "--config", path, "--json"},
		{"list", "-config", path, "-plugin", "demo", "--json"},
	} {
		out, stderr, err := executeGatewayCLI(t, args...)
		if err != nil || stderr != "" || !json.Valid([]byte(out)) {
			t.Fatalf("JSON command %v failed: stdout=%q stderr=%q err=%v", args, out, stderr, err)
		}
		for _, prohibited := range []string{"synthetic-private", "never-contact.invalid", "synthetic-login-output", "disabled-login-executed", "printf"} {
			if strings.Contains(out, prohibited) {
				t.Fatalf("read-only command leaked %q: %v", prohibited, args)
			}
		}
	}
	out, stderr, err := executeGatewayCLI(t, "plugin", "inspect", "sleepy", "--config", path, "--json", "--verbose")
	var plugin cliPluginInfo
	if err != nil || json.Unmarshal([]byte(out), &plugin) != nil || !plugin.Disabled || plugin.Status != "disabled" ||
		len(plugin.Tools) != 1 || !plugin.Tools[0].Disabled || !strings.Contains(stderr, "DEBUG") {
		t.Fatalf("disabled/verbose inspection failed: %q %q %v", out, stderr, err)
	}

	out, _, err = executeGatewayCLI(t, "list", "-config="+path, "-plugin=demo")
	if err != nil || out != "demo_count cli\ndemo_fetch get\n" {
		t.Fatalf("legacy list output changed: %q %v", out, err)
	}
	out, _, err = executeGatewayCLI(t, "validate", "-config", path)
	if err != nil || out != "valid: 2 plugins, 1 accounts\n" {
		t.Fatalf("legacy validate output changed: %q %v", out, err)
	}
	out, _, err = executeGatewayCLI(t, "status", "-config", path, "-plugin", "demo")
	if err != nil || out != "demo ok\n" {
		t.Fatalf("legacy status output changed: %q %v", out, err)
	}
	out, _, err = executeGatewayCLI(t, "auth", "login", "demo", "--config", path)
	if err != nil || out != "synthetic-private-login-instructions\n" {
		t.Fatalf("login instruction output changed: %q %v", out, err)
	}

	t.Setenv("CLI_TEST_ACCOUNT", "")
	out, stderr, err = executeGatewayCLI(t, "doctor", "--config", path, "--json")
	if err == nil || stderr != "" || !json.Valid([]byte(out)) || !strings.Contains(out, `"ok":false`) {
		t.Fatalf("doctor did not report failed prerequisite: %q %q %v", out, stderr, err)
	}
}

func TestCLIDisabledPluginDoesNotConnectOrLogin(t *testing.T) {
	path := cliFixture(t)
	for _, args := range [][]string{
		{"auth", "login", "sleepy", "--run", "--config", path},
		{"login", "-plugin", "sleepy", "-run", "-config", path},
	} {
		out, stderr, err := executeGatewayCLI(t, args...)
		if err == nil || !strings.Contains(err.Error(), "disabled") || out != "" || stderr != "" {
			t.Fatalf("disabled login unexpectedly executed: %q %q %v", out, stderr, err)
		}
	}
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	p, err := cliFindPlugin(c, "sleepy")
	if err != nil {
		t.Fatal(err)
	}
	ops, cleanup, err := p.connect(context.Background())
	defer cleanup()
	if err != nil || len(ops) != 0 {
		t.Fatalf("disabled plugin connected: %v", err)
	}
	if status, ok := p.check(); status != "disabled" || !ok {
		t.Fatalf("unexpected disabled probe: %s %t", status, ok)
	}
	out, _, err := executeGatewayCLI(t, "plugin", "list", "--config", path)
	if err != nil || !strings.Contains(out, "sleepy disabled") {
		t.Fatalf("disabled plugin not visible: %q %v", out, err)
	}
}

func TestCLIImportCompatibilityAndLiteralFlagValue(t *testing.T) {
	t.Chdir(t.TempDir())
	writeCLIFixture(t, "-config", `openapi: 3.0.3
info: {title: Synthetic, version: "1"}
servers: [{url: "https://example.invalid"}]
paths:
  /read:
    get:
      operationId: read
      summary: Synthetic read
      responses:
        "200": {description: OK}
`)
	old, stderr, err := executeGatewayCLI(t, "import-openapi", "-file", "-config", "-name", "demo", "-operation", "read")
	if err != nil || stderr != "" || !strings.Contains(old, "name: demo") {
		t.Fatalf("legacy import failed: %q %q %v", old, stderr, err)
	}
	modern, stderr, err := executeGatewayCLI(t, "import", "openapi", "--name", "demo", "--operation", "read", "--", "-config")
	if err != nil || stderr != "" || modern != old {
		t.Fatalf("new import changed YAML or literal filename: %q %q %v", modern, stderr, err)
	}
}

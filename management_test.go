package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v4"
)

func manage(t *testing.T, wantOK bool, args ...string) string {
	t.Helper()
	cmd := newGatewayCommand()
	var out bytes.Buffer
	cmd.SetArgs(args)
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	if err := cmd.Execute(); (err == nil) != wantOK {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

func testConfigFile(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(filepath.Join(dir, "plugins"), os.DirFS("examples/plugins")); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "gateway.yaml")
	b, err := os.ReadFile("examples/quickstart.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err = os.WriteFile(path, append([]byte("# keep this comment\n"), b...), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}
func TestManagementRoundTrip(t *testing.T) {
	path := testConfigFile(t)
	read := func() []byte {
		b, e := os.ReadFile(path)
		if e != nil {
			t.Fatal(e)
		}
		return b
	}
	original := read()
	call := func(ok bool, args ...string) string {
		t.Helper()
		return manage(t, ok, append([]string{"--config", path, "--json"}, args...)...)
	}
	if result := call(true, "plugin", "add", "plugins/obsidian.yaml"); !json.Valid([]byte(result)) || !strings.Contains(result, `"applied":false`) || !bytes.Equal(original, read()) {
		t.Fatal("preview wrote or emitted invalid status")
	}
	call(true, "plugin", "add", "plugins/obsidian.yaml", "--apply")
	call(true, "account", "create", "notes", "--token-env", "NOTES_FIXTURE", "--apply")
	call(true, "account", "grant", "notes", "obsidian_count", "--apply")
	call(true, "plugin", "disable", "obsidian", "--apply")
	c, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.loaded) != 2 || !c.loaded[1].Disabled || len(c.Accounts) != 2 || len(c.Accounts[1].Allow) != 1 {
		t.Fatal("disabled state or grants lost")
	}
	ops, cleanup, e := c.loaded[1].connect(context.Background())
	defer cleanup()
	if e != nil || len(ops) > 0 {
		t.Fatal("disabled plugin available")
	}
	call(true, "plugin", "enable", "obsidian", "--apply")
	c, err = loadConfig(path)
	if err != nil || c.loaded[1].Disabled {
		t.Fatal("plugin not restored", err)
	}
	before := read()
	for _, args := range [][]string{
		{"plugin", "remove", "obsidian"}, {"account", "create", "notes", "--token-env", "SECOND"},
		{"account", "grant", "notes", "*"}, {"account", "grant", "notes", "obsidian_count"},
		{"account", "revoke", "notes", "obsidian_read"}, {"plugin", "add", "../test.yaml"},
		{"plugin", "enable", "missing"}, {"account", "create", "other", "--token-env", "NOTES_FIXTURE"},
	} {
		call(false, append(args, "--apply")...)
		if !bytes.Equal(before, read()) {
			t.Fatal("failed change modified config")
		}
	}
	call(true, "account", "revoke", "notes", "obsidian_count", "--apply")
	call(true, "plugin", "disable", "obsidian", "--apply")
	call(true, "plugin", "remove", "obsidian", "--apply")
	c, err = loadConfig(path)
	if err != nil || len(c.loaded) != 1 || len(c.Disabled) != 0 || len(c.Accounts[1].Allow) > 0 {
		t.Fatal("remove/revoke failed", err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 || !bytes.Contains(read(), []byte("# keep this comment")) {
		t.Fatal("mode or comment lost")
	}
	if _, err = os.Stat(filepath.Join(filepath.Dir(path), "plugins/obsidian.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestRefuseAmbiguousConfigEdits(t *testing.T) {
	path := testConfigFile(t)
	alias := path + ".link"
	if err := os.Symlink(path, alias); err != nil {
		t.Fatal(err)
	}
	manage(t, false, "--config", alias, "plugin", "disable", "aihot", "--apply")
	if _, e := os.Readlink(alias); e != nil {
		t.Fatal("replaced symlink")
	}
	original, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	for _, tail := range []string{"listen: a\nlisten: b\n", "---\nplugins: []\n", "unrecognized: true\n", "disabled: [unknown]\n"} {
		data := append(bytes.Clone(original), tail...)
		if _, e := parseConfig(path, data); e == nil {
			t.Fatal("invalid config accepted", tail)
		}
	}
}

func TestImportOnlySelectedMCPTools(t *testing.T) {
	t.Setenv("MCP_IMPORT_ENV", "synthetic-import-credential")
	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, &mcp.ServerOptions{PageSize: 1})
	for _, name := range []string{"hidden", "read"} {
		s.AddTool(gatewayTestTool(name), func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			t.Error("import invoked a tool")
			return &mcp.CallToolResult{}, nil
		})
	}
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s }, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+os.Getenv("MCP_IMPORT_ENV") {
			t.Error("missing upstream authentication")
		}
		handler.ServeHTTP(w, r)
	}))
	defer srv.Close()
	args := []string{"import", "mcp", srv.URL, "--name", "demo", "--auth-env", "MCP_IMPORT_ENV", "--tool", "read=items"}
	out := manage(t, true, args...)
	var p Plugin
	if err := yaml.Load([]byte(out), &p, yaml.WithKnownFields()); err != nil || p.MCP == nil || p.Name != "demo" || len(p.MCP.Tools) != 1 || p.MCP.Tools["read"] != "items" || strings.Contains(out, os.Getenv("MCP_IMPORT_ENV")) {
		t.Fatal("invalid import", err)
	}
	for _, mapping := range []string{"read=other", "hidden=items", "typo", "hidden=invalid-alias"} {
		manage(t, false, append(args, "--tool", mapping)...)
	}
}

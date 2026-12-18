package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"go.yaml.in/yaml/v4"
)

func exampleOp(t *testing.T, file string) Definition {
	t.Helper()
	var p Plugin
	if err := decodeFile("examples/plugins/"+file+".yaml", &p); err != nil {
		t.Fatal(err)
	}
	return p.Tools[0]
}

func invokeText(op Operation, input string) (string, error) {
	r, err := op.Invoke(context.Background(), json.RawMessage(input))
	if err != nil {
		return "", err
	}
	return r.Content[0].(*mcp.TextContent).Text, nil
}

func TestOpenAPIThroughGateway(t *testing.T) {
	var hits atomic.Int32
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "GET" || r.URL.Path != "/v1/list" || r.URL.Query().Get("limit") != "1" || r.URL.Query().Get("q") != "& x" || r.Header.Get("Authorization") != "" {
			t.Error("wrong request")
		}
		hits.Add(1)
		fmt.Fprint(w, `{"count":1}`)
	}))
	defer api.Close()
	spec := `openapi: 3.1.0
info: {title: test, version: v1}
servers:
  - url: ` + api.URL + `/v1
paths:
  /list:
    get:
      operationId: list
      parameters:
        - {$ref: '#/components/parameters/L'}
        - {name: q, in: query, schema: {type: string}}
      responses: {'200': {description: OK}}
components:
  parameters:
    L: {name: limit, in: query, required: true, schema: {type: integer, minimum: 1, maximum: 2}}
`
	out, err := importOpenAPI([]byte(spec), "news", "list")
	if err != nil {
		t.Fatal(err)
	}
	var p Plugin
	if err = yaml.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	op, err := p.Tools[0].compile(p.Name)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{`{}`, `null`, `{"limit":0}`, `{"limit":3}`, `{"limit":1.1}`, `{"limit":1,"url":"bad"}`} {
		if _, err := invokeText(op, bad); err == nil {
			t.Error("invalid input accepted", bad)
		}
	}
	t.Setenv("NEWS_ACCOUNT", "news-fixture")
	h, err := newHandler([]Principal{{TokenEnv: "NEWS_ACCOUNT", Allow: []string{"news_list"}}}, []Operation{op})
	if err != nil {
		t.Fatal(err)
	}
	gateway := httptest.NewServer(h)
	defer gateway.Close()
	session := gatewayTestConnect(t, gateway.URL+"/mcp", os.Getenv("NEWS_ACCOUNT"))
	r, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: "news_list", Arguments: map[string]any{"limit": 1, "q": "& x"}})
	if err != nil || r.IsError || r.Content[0].(*mcp.TextContent).Text != `{"count":1}` || hits.Load() != 1 {
		t.Fatal("failed GET chain", err)
	}
	for _, bad := range []string{
		spec + "security: [{auth: []}]\n", strings.Replace(spec, "get:", "post:", 1), strings.Replace(spec, "/list:", "/list/{name}:", 1),
		strings.Replace(spec, "#/components/parameters/L", "https://example.invalid/param", 1),
		strings.Replace(spec, "in: query", "in: header", 2), strings.Replace(spec, "type: string", "type: object", 1),
	} {
		if _, err := importOpenAPI([]byte(bad), "news", "list"); err == nil {
			t.Error("unsupported import accepted")
		}
	}
}

func TestHTTPBoundaries(t *testing.T) {
	var redirected atomic.Bool
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer fixture" {
			t.Error("missing upstream authorization")
		}
		switch r.URL.Path {
		case "/redirect":
			http.Redirect(w, r, "/other", 302)
		case "/other":
			redirected.Store(true)
		case "/fail":
			http.Error(w, "secret upstream error", 500)
		case "/large":
			fmt.Fprint(w, strings.Repeat(" ", maxResult)+"{}")
		default:
			fmt.Fprint(w, "html")
		}
	}))
	defer api.Close()
	d := exampleOp(t, "aihot")
	d.AuthEnv = "API_FIXTURE"
	t.Setenv(d.AuthEnv, "fixture")
	for _, path := range []string{"/redirect", "/fail", "/large", "/bad"} {
		d.Get = api.URL + path
		op, e := d.compile("demo")
		if e != nil {
			t.Fatal(e)
		}
		if _, e = invokeText(op, "{}"); e == nil || strings.Contains(e.Error(), "secret") {
			t.Error(path)
		}
	}
	if redirected.Load() {
		t.Error("followed redirect")
	}
}

func TestCLIArgv(t *testing.T) {
	var p Plugin
	if err := decodeFile("examples/plugins/obsidian.yaml", &p); err != nil {
		t.Fatal(err)
	}
	d := p.Tools[2]
	d.Argv = []string{"printf", "%s", "{text}"}
	op, err := d.compile("demo")
	if err != nil {
		t.Fatal(err)
	}
	got, e := invokeText(op, `{"text":"  $(echo hi) ' ; & {text} "}`)
	if e != nil || got != "  $(echo hi) ' ; & {text} " {
		t.Fatal("argument modified", e)
	}
	for _, s := range []string{`{"text":"-v"}`, `{}`, `{"text":"bad\nline"}`, `{"text":"bad\\nline"}`, `{"text":"ok","path":"unknown"}`} {
		if _, e := invokeText(op, s); e == nil {
			t.Error("accepted", s)
		}
	}
	d = exampleOp(t, "obsidian")
	d.Argv = []string{"printf", "Error: failed"}
	op, err = d.compile("demo")
	if err != nil {
		t.Fatal(err)
	}
	if _, e = invokeText(op, "{}"); e == nil {
		t.Error("accepted a zero-exit CLI error")
	}
	d.Argv = []string{"env"}
	t.Setenv("TEST_GATEWAY_SECRET", "synthetic")
	if result, e := d.execute(context.Background(), nil); e != nil || strings.Contains(result, "TEST_GATEWAY_SECRET") {
		t.Error("unexpected environment")
	}
	d.Argv = []string{"sleep", "5"}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, e = d.execute(ctx, nil); e == nil || time.Since(start) > 2*time.Second {
		t.Error("command timeout")
	}
	var w limitedOutput
	if _, e = w.Write(make([]byte, maxResult+1)); e == nil {
		t.Fatal("oversized output")
	}
}

func TestConfigAndLogin(t *testing.T) {
	if _, e := loadConfig("examples/gateway.yaml"); e != nil {
		t.Fatal(e)
	}
	dir := t.TempDir()
	file := filepath.Join(dir, "gateway.yaml")
	config := "accounts: [{name: reader, token_env: DEMO_KEY, allow: [demo_count]}]\nplugins: [demo.yaml]\n"
	write := func(path, s string) {
		if e := os.WriteFile(path, []byte(s), 0600); e != nil {
			t.Fatal(e)
		}
	}
	write(file, config)
	d := exampleOp(t, "obsidian")
	d.Argv = []string{"printf", "10"}
	p := Plugin{Name: "demo", LoginArgv: []string{"true"}, Tools: []Definition{d}, Health: &Probe{Tool: "count", Match: "^10$"}}
	b, _ := yaml.Marshal(p)
	write(filepath.Join(dir, "demo.yaml"), string(b))
	for _, cmd := range []string{"validate", "list", "status", "login"} {
		args := []string{cmd, "-config", file}
		if cmd == "login" {
			args = append(args, "-run", "-plugin", "demo")
		}
		if err := run(args); err != nil {
			t.Fatal(err)
		}
	}
	for _, bad := range []string{strings.Replace(config, "demo_count", "*", 1), config + "other: foo", config + "---\nother: foo", strings.Replace(config, "demo.yaml", "demo.yaml, demo.yaml", 1), strings.Replace(config, "demo.yaml", "../demo.yaml", 1)} {
		write(file, bad)
		if _, e := loadConfig(file); e == nil {
			t.Fatal("bad config accepted")
		}
	}
}

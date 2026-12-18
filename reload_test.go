package main

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestReloadRevokesExistingClientAndKeepsLastValidConfig(t *testing.T) {
	ctx := context.Background()
	d := exampleOp(t, "obsidian")
	d.Argv = []string{"printf", "42"}
	op, e := d.compile("demo")
	if e != nil {
		t.Fatal(e)
	}
	p := Plugin{Name: "demo", Tools: []Definition{d}, local: []Operation{op},
		MCP: &Remote{URL: "http://127.0.0.1:1/mcp", AuthEnv: "UNAVAILABLE_DEMO", Tools: map[string]string{"example": "other"}}}
	t.Setenv("UNAVAILABLE_DEMO", "")
	t.Setenv("RELOAD_TEST", "reload-fixture")
	c := Config{Accounts: []Principal{{TokenEnv: "RELOAD_TEST", Allow: []string{"demo_count", "demo_other"}}}, loaded: []Plugin{p}}
	var l live
	if err := l.install(ctx, &c); err != nil {
		t.Fatal(err)
	}
	defer func() { l.cleanup() }()
	server := httptest.NewServer(&l)
	defer server.Close()
	client := gatewayTestConnect(t, server.URL+"/mcp", "reload-fixture")
	list, err := client.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != "demo_count" {
		t.Fatal("offline isolation", err)
	}
	bad := c
	bad.Accounts = []Principal{{TokenEnv: "UNAVAILABLE_DEMO"}}
	if err = l.install(ctx, &bad); err == nil {
		t.Fatal("bad credential accepted")
	}
	params := &mcp.CallToolParams{Name: "demo_count"}
	r, err := client.CallTool(ctx, params)
	if err != nil || r.IsError || r.Content[0].(*mcp.TextContent).Text != "42" {
		t.Fatal("old handler lost", err)
	}
	c.Accounts[0].Allow = nil
	if err = l.install(ctx, &c); err != nil {
		t.Fatal(err)
	}
	if _, err = client.CallTool(ctx, params); err == nil {
		t.Fatal("revoked call succeeded")
	}
	list, err = client.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 0 {
		t.Fatal("revoked tool listed", err)
	}
}

func TestProfiles(t *testing.T) {
	for _, profile := range []string{"gateway", "lxc", "desktop", "quickstart"} {
		if _, err := loadConfig("examples/" + profile + ".yaml"); err != nil {
			t.Fatal(err)
		}
	}
}

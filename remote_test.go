package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestRemoteSDKForwarding(t *testing.T) {
	t.Setenv("GATEWAY_TEST_UPSTREAM", "upstream-test-token")
	t.Setenv("GATEWAY_TEST_CONSUMER", "consumer-test-token")
	var unauthorized, deleted, hiddenCalls atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "upstream", Version: "1"}, &mcp.ServerOptions{PageSize: 1})
	upstream.AddTool(gatewayTestTool("a_hidden"), func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		hiddenCalls.Add(1)
		return &mcp.CallToolResult{}, nil
	})
	upstream.AddTool(gatewayTestTool("b_read"), func(_ context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		var args map[string]any
		if err := json.Unmarshal(req.Params.Arguments, &args); err != nil {
			return nil, err
		}
		return &mcp.CallToolResult{
			Content: []mcp.Content{
				&mcp.TextContent{Text: "upstream text"},
				&mcp.ImageContent{Data: []byte{4, 5, 6}, MIMEType: "image/png"},
			},
			StructuredContent: args,
		}, nil
	})
	upstream.AddTool(gatewayTestTool("c_second"), func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "second"}}}, nil
	})
	// Stateful upstream, paginated list, and actual SDK JSON/SSE.
	upstreamHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)
	remote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Sentry-Bearer upstream-test-token" {
			unauthorized.Add(1)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method == http.MethodDelete {
			deleted.Add(1)
		}
		upstreamHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(remote.Close)

	setupCtx, cancelSetup := context.WithTimeout(context.Background(), 5*time.Second)
	ops, closeRemote, err := remoteOps(setupCtx, "sentry", Remote{
		URL: remote.URL, AuthEnv: "GATEWAY_TEST_UPSTREAM", AuthScheme: "Sentry-Bearer",
		Tools: map[string]string{"b_read": "read", "c_second": "second"},
	})
	cancelSetup()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeRemote)
	if len(ops) != 2 || ops[0].Spec.Name != "sentry_read" || ops[1].Spec.Name != "sentry_second" {
		t.Fatalf("incorrect selected/mapped operations: %v", ops)
	}

	gateway, err := newHandler([]Principal{{TokenEnv: "GATEWAY_TEST_CONSUMER", Allow: []string{"sentry_read", "sentry_second", "offline_read"}}}, ops)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(gateway)
	t.Cleanup(server.Close)
	session := gatewayTestConnect(t, server.URL+"/mcp", "consumer-test-token")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	list, err := session.ListTools(ctx, nil)
	if err != nil || len(list.Tools) != 2 || list.Tools[0].Name != "sentry_read" || list.Tools[1].Name != "sentry_second" {
		t.Fatalf("mapped discovery failed: %#v, %v", list, err)
	}
	for _, denied := range []string{"sentry_a_hidden", "b_read", "offline_read"} {
		if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: denied}); err == nil {
			t.Fatalf("unmapped tool callable: %s", denied)
		}
	}
	result, err := session.CallTool(ctx, &mcp.CallToolParams{
		Name: "sentry_read", Arguments: map[string]any{"query": "sample", "count": 3},
	})
	if err != nil || result.IsError || len(result.Content) != 2 {
		t.Fatalf("forwarding failed: %#v, %v", result, err)
	}
	image, ok := result.Content[1].(*mcp.ImageContent)
	if !ok || string(image.Data) != string([]byte{4, 5, 6}) || image.MIMEType != "image/png" {
		t.Fatal("forwarded image changed")
	}
	structured, ok := result.StructuredContent.(map[string]any)
	if !ok || structured["query"] != "sample" || structured["count"] != float64(3) {
		t.Fatalf("forwarded structured content changed: %#v", result.StructuredContent)
	}
	second, err := session.CallTool(ctx, &mcp.CallToolParams{Name: "sentry_second"})
	if err != nil || len(second.Content) != 1 || second.Content[0].(*mcp.TextContent).Text != "second" {
		t.Fatalf("second mapped tool failed: %#v, %v", second, err)
	}
	if unauthorized.Load() != 0 || hiddenCalls.Load() != 0 {
		t.Fatalf("unexpected unauthorized or hidden upstream calls")
	}
	closeRemote()
	closeRemote()
	if deleted.Load() != 1 {
		t.Fatalf("expected one session DELETE, got %d", deleted.Load())
	}
	if _, err := ops[0].Invoke(ctx, json.RawMessage("{}")); err == nil {
		t.Fatal("call succeeded after session close")
	}
}

func TestRemoteRejectsRedirectAndMasksErrors(t *testing.T) {
	t.Setenv("GATEWAY_TEST_REDIRECT", "redirect-test-token")
	var targetCalls atomic.Int32
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		targetCalls.Add(1)
		http.Error(w, "unexpected redirect", http.StatusBadRequest)
	}))
	t.Cleanup(target.Close)
	redirect := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL, http.StatusTemporaryRedirect)
	}))
	t.Cleanup(redirect.Close)
	config := Remote{URL: redirect.URL, AuthEnv: "GATEWAY_TEST_REDIRECT", Tools: map[string]string{"read": "read"}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, closeRemote, err := remoteOps(ctx, "test", config); err == nil {
		closeRemote()
		t.Fatal("redirect accepted")
	} else if strings.Contains(err.Error(), target.URL) || strings.Contains(err.Error(), "redirect-test-token") {
		t.Fatal("discovery error exposed private details")
	}
	if targetCalls.Load() != 0 {
		t.Fatal("redirect target received a request")
	}
	t.Setenv("GATEWAY_TEST_MISSING", "")
	config.AuthEnv = "GATEWAY_TEST_MISSING"
	if _, _, err := remoteOps(ctx, "test", config); err == nil {
		t.Fatal("missing remote credential accepted")
	}
	if _, _, err := remoteOps(ctx, "test_", config); err == nil {
		t.Fatal("trailing prefix separator accepted")
	}
}

func TestRemoteNoImplicitAuthenticationAndCancellation(t *testing.T) {
	t.Setenv("GATEWAY_TEST_UNUSED_AUTH", "unused-test-token")
	entered := make(chan struct{}, 1)
	canceled := make(chan struct{}, 1)
	var unexpectedAuth atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "cancel", Version: "1"}, nil)
	upstream.AddTool(gatewayTestTool("wait"), func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		entered <- struct{}{}
		<-ctx.Done()
		canceled <- struct{}{}
		return nil, ctx.Err()
	})
	upstreamHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, PropagateRequestCancellation: true,
	})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			unexpectedAuth.Add(1)
		}
		upstreamHandler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	setup, cancelSetup := context.WithTimeout(context.Background(), 5*time.Second)
	ops, closeRemote, err := remoteOps(setup, "sample", Remote{URL: server.URL, Tools: map[string]string{"wait": "wait"}})
	cancelSetup()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeRemote)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	finished := make(chan error, 1)
	go func() {
		_, err := ops[0].Invoke(ctx, json.RawMessage("{}"))
		finished <- err
	}()
	select {
	case <-entered:
	case <-time.After(5 * time.Second):
		t.Fatal("remote tool did not start")
	}
	cancel()
	select {
	case err := <-finished:
		if err == nil {
			t.Fatal("canceled remote call reported success")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("remote call did not return on cancellation")
	}
	select {
	case <-canceled:
	case <-time.After(5 * time.Second):
		t.Fatal("remote server did not observe cancellation")
	}
	if unexpectedAuth.Load() != 0 {
		t.Fatal("unexpected implicit upstream authorization")
	}
}

func TestRemoteDefaultBearerAndExpiredSession(t *testing.T) {
	t.Setenv("GATEWAY_TEST_DEFAULT_BEARER", "default-test-token")
	var expired atomic.Bool
	var wrongAuth atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "expiry", Version: "1"}, nil)
	upstream.AddTool(gatewayTestTool("read"), func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	handler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream },
		&mcp.StreamableHTTPOptions{JSONResponse: true})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer default-test-token" {
			wrongAuth.Add(1)
			http.Error(w, "Unauthorized", http.StatusUnauthorized)
			return
		}
		if expired.Load() {
			// Simulate the remote endpoint discarding its session.
			http.Error(w, "synthetic private session details", http.StatusNotFound)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	config := Remote{URL: server.URL, AuthEnv: "GATEWAY_TEST_DEFAULT_BEARER", Tools: map[string]string{"read": "read"}}
	ops, closeRemote, err := remoteOps(ctx, "test", config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(closeRemote)
	expired.Store(true)
	if _, err := ops[0].Invoke(ctx, json.RawMessage("{}")); err == nil || strings.Contains(err.Error(), "private session details") {
		t.Fatalf("expired session should return a sanitized error: %v", err)
	}
	if wrongAuth.Load() != 0 {
		t.Fatal("default Bearer authorization was not applied")
	}
}

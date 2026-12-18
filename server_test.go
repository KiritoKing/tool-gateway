package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func gatewayTestTool(name string) *mcp.Tool {
	return &mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}
}

func gatewayTestConnect(t *testing.T, endpoint, token string) *mcp.ClientSession {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil).
		Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: endpoint,
			HTTPClient: &http.Client{
				Transport: remoteAuthTransport{base: http.DefaultTransport, authorization: "Bearer " + token},
				Timeout:   5 * time.Second,
			},
			DisableStandaloneSSE: true,
		}, &mcp.ClientSessionOptions{ProtocolVersion: "2025-06-18"})
	if err != nil {
		t.Fatalf("SDK connection: %v", err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func TestGatewayAuthorization(t *testing.T) {
	t.Setenv("GATEWAY_TEST_ALPHA", "alpha-test-token")
	t.Setenv("GATEWAY_TEST_BETA", "beta-test-token")
	var alphaCalls, betaCalls atomic.Int32
	makeOp := func(name string, calls *atomic.Int32) Operation {
		return Operation{
			Spec: gatewayTestTool(name),
			Invoke: func(_ context.Context, args json.RawMessage) (*mcp.CallToolResult, error) {
				calls.Add(1)
				var received map[string]any
				if err := json.Unmarshal(args, &received); err != nil {
					return nil, err
				}
				return &mcp.CallToolResult{
					StructuredContent: received,
					Content: []mcp.Content{
						&mcp.ImageContent{Data: []byte{1, 2, 3}, MIMEType: "image/png"},
					},
				}, nil
			},
		}
	}
	handler, err := newHandler([]Principal{
		{Name: "alpha", TokenEnv: "GATEWAY_TEST_ALPHA", Allow: []string{"alpha_read", "offline_read"}},
		{Name: "beta", TokenEnv: "GATEWAY_TEST_BETA", Allow: []string{"beta_read"}},
	}, []Operation{
		makeOp("alpha_read", &alphaCalls),
		makeOp("beta_read", &betaCalls),
		makeOp("alpha_read_extra", &betaCalls),
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, account := range []struct{ token, allowed, denied string }{
		{"alpha-test-token", "alpha_read", "beta_read"},
		{"beta-test-token", "beta_read", "alpha_read"},
	} {
		session := gatewayTestConnect(t, server.URL+"/mcp", account.token)
		list, err := session.ListTools(ctx, nil)
		if err != nil || len(list.Tools) != 1 || list.Tools[0].Name != account.allowed {
			t.Fatalf("unexpected discovery: %#v, %v", list, err)
		}
		for _, denied := range []string{account.denied, "alpha_read_extra", "offline_read"} {
			if _, err := session.CallTool(ctx, &mcp.CallToolParams{Name: denied}); err == nil {
				t.Fatalf("unauthorized direct call succeeded: %s", denied)
			}
		}
		result, err := session.CallTool(ctx, &mcp.CallToolParams{
			Name: account.allowed, Arguments: map[string]any{"label": "sample"},
		})
		if err != nil || result.IsError || len(result.Content) != 1 {
			t.Fatalf("authorized call failed: %#v, %v", result, err)
		}
		img, ok := result.Content[0].(*mcp.ImageContent)
		if !ok || string(img.Data) != string([]byte{1, 2, 3}) || img.MIMEType != "image/png" {
			t.Fatalf("image result changed: %#v", result.Content)
		}
		structured, ok := result.StructuredContent.(map[string]any)
		if !ok || structured["label"] != "sample" {
			t.Fatalf("structured result changed: %#v", result.StructuredContent)
		}
	}
	if alphaCalls.Load() != 1 || betaCalls.Load() != 1 {
		t.Fatalf("unexpected invocation counts: alpha=%d beta=%d", alphaCalls.Load(), betaCalls.Load())
	}

	// A stateless caller does not need to initialize before making a request.
	response := gatewayTestRequest(handler, "/mcp", "Bearer alpha-test-token", "", `{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"beta_read","arguments":{}}}`)
	var rpc struct {
		Error json.RawMessage `json:"error"`
	}
	if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &rpc) != nil || len(rpc.Error) == 0 || betaCalls.Load() != 1 {
		t.Fatalf("direct call bypassed authorization: status %d", response.Code)
	}
}

func gatewayTestRequest(handler http.Handler, path, auth, origin, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "http://gateway.example"+path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestGatewayHTTPBoundaries(t *testing.T) {
	t.Setenv("GATEWAY_TEST_HTTP", "http-test-token")
	handler, err := newHandler([]Principal{{TokenEnv: "GATEWAY_TEST_HTTP", Allow: []string{"unavailable"}}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	const body = `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`
	for _, tc := range []struct {
		path, auth, origin string
		status             int
	}{
		{"/health", "Bearer http-test-token", "", http.StatusNotFound},
		{"/mcp/", "Bearer http-test-token", "", http.StatusNotFound},
		{"/mcp", "", "", http.StatusUnauthorized},
		{"/mcp", "Basic http-test-token", "", http.StatusUnauthorized},
		{"/mcp", "Bearer bad-token", "", http.StatusUnauthorized},
		{"/mcp", "Bearer http-test-token", "https://gateway.example", http.StatusForbidden},
		{"/mcp", "Bearer http-test-token", "http://evil.example", http.StatusForbidden},
		{"/mcp", "Bearer http-test-token", "null", http.StatusForbidden},
		{"/mcp", "Bearer http-test-token", "http://gateway.example", http.StatusOK},
	} {
		if response := gatewayTestRequest(handler, tc.path, tc.auth, tc.origin, body); response.Code != tc.status {
			t.Errorf("path=%s origin=%s: got status %d, want %d", tc.path, tc.origin, response.Code, tc.status)
		}
	}
	req := httptest.NewRequest(http.MethodPost, "/mcp", strings.NewReader(body))
	req.Header.Add("Authorization", "Bearer http-test-token")
	req.Header.Add("Authorization", "Bearer another-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("multiple authorization headers: %d", rec.Code)
	}
	oversized := gatewayTestRequest(handler, "/mcp", "Bearer http-test-token", "", strings.Repeat(" ", gatewayMaxRequestBytes+1))
	if oversized.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized request: status %d", oversized.Code)
	}
}

func TestGatewayRejectsBadCredentialsAndOperations(t *testing.T) {
	t.Setenv("GATEWAY_TEST_EMPTY", "")
	t.Setenv("GATEWAY_TEST_SPACE", " ")
	t.Setenv("GATEWAY_TEST_ONE", "same-test-token")
	t.Setenv("GATEWAY_TEST_TWO", "same-test-token")
	for _, principals := range [][]Principal{
		{{TokenEnv: "GATEWAY_TEST_EMPTY"}},
		{{TokenEnv: "GATEWAY_TEST_SPACE"}},
		{{TokenEnv: "GATEWAY_TEST_ONE"}, {TokenEnv: "GATEWAY_TEST_TWO"}},
	} {
		if _, err := newHandler(principals, nil); err == nil || strings.Contains(err.Error(), "same-test-token") {
			t.Fatalf("bad or duplicate credentials accepted or exposed: %v", err)
		}
	}
	op := Operation{Spec: gatewayTestTool("test_read"), Invoke: func(context.Context, json.RawMessage) (*mcp.CallToolResult, error) {
		return nil, errors.New("unused")
	}}
	if _, err := newHandler(nil, []Operation{op, op}); err == nil {
		t.Fatal("duplicate global name accepted")
	}
	op.Spec = &mcp.Tool{Name: "test_read"}
	if _, err := newHandler([]Principal{{TokenEnv: "GATEWAY_TEST_ONE", Allow: []string{"test_read"}}}, []Operation{op}); err == nil {
		t.Fatal("invalid tool schema accepted")
	}
}

func TestGatewayCallCancellationAndSanitizedFailure(t *testing.T) {
	t.Setenv("GATEWAY_TEST_CANCEL", "cancel-test-token")
	started := make(chan time.Time, 1)
	done := make(chan struct{})
	handler, err := newHandler([]Principal{{TokenEnv: "GATEWAY_TEST_CANCEL", Allow: []string{"test_wait", "test_fail"}}}, []Operation{
		{Spec: gatewayTestTool("test_wait"), Invoke: func(ctx context.Context, _ json.RawMessage) (*mcp.CallToolResult, error) {
			deadline, _ := ctx.Deadline()
			started <- deadline
			<-ctx.Done()
			close(done)
			return nil, ctx.Err()
		}},
		{Spec: gatewayTestTool("test_fail"), Invoke: func(context.Context, json.RawMessage) (*mcp.CallToolResult, error) {
			return nil, fmt.Errorf("synthetic sensitive request cancel-test-token")
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	failure := gatewayTestRequest(handler, "/mcp", "Bearer cancel-test-token", "", `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"test_fail","arguments":{}}}`)
	if strings.Contains(failure.Body.String(), "cancel-test-token") || strings.Contains(failure.Body.String(), "sensitive request") {
		t.Fatal("invocation error exposed private details")
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"test_wait","arguments":{}}}`))
	req.Header.Set("Authorization", "Bearer cancel-test-token")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	finished := make(chan struct{})
	go func() {
		handler.ServeHTTP(httptest.NewRecorder(), req)
		close(finished)
	}()
	select {
	case deadline := <-started:
		if deadline.IsZero() || time.Until(deadline) > defaultTimeout {
			t.Fatal("invocation does not have a bounded deadline")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("tool did not start")
	}
	cancel()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP cancellation did not reach invocation")
	}
	select {
	case <-finished:
	case <-time.After(5 * time.Second):
		t.Fatal("HTTP handler did not finish")
	}
}

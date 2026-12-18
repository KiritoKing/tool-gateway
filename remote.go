package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type remoteAuthTransport struct {
	base          http.RoundTripper
	authorization string
}

func (t remoteAuthTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	out := req.Clone(req.Context())
	out.Header.Del("Authorization")
	if t.authorization != "" {
		out.Header.Set("Authorization", t.authorization)
	}
	return t.base.RoundTrip(out)
}

// Use the same contract for imported MCP tools, config validation and forwarding.
func (r Remote) validate(prefix string) error {
	if !ident.MatchString(prefix) || strings.HasSuffix(prefix, "_") || len(r.Tools) == 0 || endpoint(r.URL) != nil {
		return errors.New("invalid MCP name, tools or endpoint")
	}
	if r.AuthEnv != "" && !ident.MatchString(r.AuthEnv) || r.AuthScheme != "" && (r.AuthEnv == "" || r.AuthScheme != "Bearer" && r.AuthScheme != "Sentry-Bearer") {
		return errors.New("invalid MCP authentication options")
	}
	mapped := make(map[string]bool, len(r.Tools))
	for upstream, alias := range r.Tools {
		if !validGatewayToolName(upstream) || !ident.MatchString(alias) || mapped[alias] {
			return errors.New("invalid or duplicate remote tool mapping")
		}
		mapped[alias] = true
	}
	return nil
}

// remoteOps discovers one plugin and creates operations backed by its SDK
// session. Its discovery context is only used for startup.
func remoteOps(ctx context.Context, prefix string, r Remote) ([]Operation, func(), error) {
	if err := r.validate(prefix); err != nil {
		return nil, nil, err
	}
	var authorization string
	if r.AuthEnv != "" {
		token := os.Getenv(r.AuthEnv)
		if !validGatewayToken(token) {
			return nil, nil, errors.New("missing or invalid remote MCP credential")
		}
		scheme := r.AuthScheme
		if scheme == "" {
			scheme = "Bearer"
		}
		authorization = scheme + " " + token
	}

	transport := http.DefaultTransport.(*http.Transport).Clone()
	httpClient := &http.Client{
		Transport: remoteAuthTransport{base: transport, authorization: authorization},
		Timeout:   defaultTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	setupCtx, stop := context.WithTimeout(ctx, defaultTimeout)
	defer stop()

	client := mcp.NewClient(&mcp.Implementation{Name: "tool-gateway", Version: gatewayVersion}, nil)
	session, err := client.Connect(setupCtx, &mcp.StreamableClientTransport{
		Endpoint:             r.URL,
		HTTPClient:           httpClient,
		DisableStandaloneSSE: true,
		MaxRetries:           -1,
	}, nil)
	if err != nil {
		transport.CloseIdleConnections()
		if setupCtx.Err() != nil {
			return nil, nil, setupCtx.Err()
		}
		return nil, nil, errors.New("remote MCP connection failed")
	}

	lifetime, stopLifetime := context.WithCancel(context.Background())
	var closeOnce sync.Once
	closeSession := func() {
		closeOnce.Do(func() {
			stopLifetime()
			_ = session.Close()
			transport.CloseIdleConnections()
		})
	}

	discovered := make(map[string]*mcp.Tool, len(r.Tools))
	cursor := ""
	seen := map[string]bool{}
	for {
		if setupCtx.Err() != nil {
			closeSession()
			return nil, nil, setupCtx.Err()
		}
		page, err := session.ListTools(setupCtx, &mcp.ListToolsParams{Cursor: cursor})
		if err != nil {
			closeSession()
			if setupCtx.Err() != nil {
				return nil, nil, setupCtx.Err()
			}
			return nil, nil, errors.New("remote MCP tool discovery failed")
		}
		for _, tool := range page.Tools {
			if _, ok := r.Tools[tool.Name]; !ok {
				continue
			}
			schema, ok := tool.InputSchema.(map[string]any)
			if discovered[tool.Name] != nil || !ok || schema["type"] != "object" {
				closeSession()
				return nil, nil, errors.New("invalid or duplicate remote tool definition")
			}
			discovered[tool.Name] = tool
		}
		cursor = page.NextCursor
		if cursor == "" {
			break
		}
		if seen[cursor] {
			closeSession()
			return nil, nil, errors.New("remote MCP pagination repeated a cursor")
		}
		seen[cursor] = true
	}
	if len(discovered) != len(r.Tools) {
		closeSession()
		return nil, nil, errors.New("configured remote MCP tool unavailable")
	}

	ops := make([]Operation, 0, len(discovered))
	for upstream, tool := range discovered {
		spec := *tool
		spec.Name = prefix + "_" + r.Tools[upstream]
		ops = append(ops, Operation{
			Spec: &spec,
			Invoke: func(ctx context.Context, args json.RawMessage) (*mcp.CallToolResult, error) {
				callCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
				defer cancel()
				stop := context.AfterFunc(lifetime, cancel)
				defer stop()
				if lifetime.Err() != nil {
					return nil, errors.New("remote MCP session closed")
				}
				result, err := session.CallTool(callCtx, &mcp.CallToolParams{
					Name: upstream, Arguments: args,
				})
				if err != nil {
					if callCtx.Err() != nil {
						return nil, callCtx.Err()
					}
					if errors.Is(err, mcp.ErrSessionMissing) || errors.Is(err, mcp.ErrConnectionClosed) {
						return nil, errors.New("remote MCP session ended")
					}
					return nil, errors.New("remote MCP invocation failed")
				}
				return result, nil
			},
		})
	}
	sort.Slice(ops, func(i, j int) bool { return ops[i].Spec.Name < ops[j].Spec.Name })
	return ops, closeSession, nil
}

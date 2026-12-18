package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

const gatewayMaxRequestBytes = 4 << 20

type gatewayAccount struct {
	digest [sha256.Size]byte
	id     string
}

// The SDK detaches legacy MCP handler contexts from HTTP cancellation.
// Keep the HTTP lifecycle available to calls on our stateless endpoint.
type gatewayRequestContextKey struct{}

func validGatewayToken(token string) bool {
	if token == "" {
		return false
	}
	for _, c := range token {
		if c <= ' ' || c >= 127 || c == ',' {
			return false
		}
	}
	return true
}

func validGatewayToolName(name string) bool {
	if name == "" || len(name) > 128 {
		return false
	}
	for _, c := range name {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' ||
			c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.') {
			return false
		}
	}
	return true
}

func newHandler(principals []Principal, ops []Operation) (http.Handler, error) {
	byName := make(map[string]Operation, len(ops))
	for _, op := range ops {
		if op.Spec == nil || op.Invoke == nil || !validGatewayToolName(op.Spec.Name) {
			return nil, errors.New("invalid gateway operation")
		}
		if _, exists := byName[op.Spec.Name]; exists {
			return nil, errors.New("duplicate gateway operation name")
		}
		byName[op.Spec.Name] = op
	}

	accounts := make([]gatewayAccount, 0, len(principals))
	seen := make(map[[sha256.Size]byte]bool, len(principals))
	servers := make(map[string]*mcp.Server, len(principals))
	for i, principal := range principals {
		token := os.Getenv(principal.TokenEnv)
		if !validGatewayToken(token) {
			return nil, errors.New("missing or invalid service account credential")
		}
		digest := sha256.Sum256([]byte(token))
		if seen[digest] {
			return nil, errors.New("duplicate service account credential")
		}
		seen[digest] = true

		server := mcp.NewServer(&mcp.Implementation{Name: "tool-gateway", Version: gatewayVersion}, &mcp.ServerOptions{
			Capabilities: &mcp.ServerCapabilities{Tools: &mcp.ToolCapabilities{}},
		})
		for _, name := range principal.Allow {
			// A configured plugin can be temporarily offline. Only its
			// currently available, explicitly allowed operations are added.
			if op, ok := byName[name]; ok {
				if err := addGatewayTool(server, op); err != nil {
					return nil, err
				}
			}
		}
		id := strconv.Itoa(i)
		servers[id] = server
		accounts = append(accounts, gatewayAccount{digest: digest, id: id})
	}
	transport := mcp.NewStreamableHTTPHandler(func(req *http.Request) *mcp.Server {
		return servers[auth.TokenInfoFromContext(req.Context()).UserID]
	}, &mcp.StreamableHTTPOptions{
		Stateless: true, JSONResponse: true, MaxRequestBodyBytes: gatewayMaxRequestBytes,
		PropagateRequestCancellation: true,
	})
	verify := func(_ context.Context, token string, r *http.Request) (*auth.TokenInfo, error) {
		if len(r.Header.Values("Authorization")) != 1 || !validGatewayToken(token) {
			return nil, auth.ErrInvalidToken
		}
		digest := sha256.Sum256([]byte(token))
		var id string
		for _, account := range accounts {
			if subtle.ConstantTimeCompare(digest[:], account.digest[:]) == 1 {
				id = account.id
			}
		}
		if id == "" {
			return nil, auth.ErrInvalidToken
		}
		return &auth.TokenInfo{UserID: id}, nil
	}
	// These are static environment-backed service keys. Rotate them by restarting.
	authenticated := auth.RequireBearerToken(verify, &auth.RequireBearerTokenOptions{
		AllowMissingExpiration: true,
	})(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Del("WWW-Authenticate")
		req := r.Clone(context.WithValue(r.Context(), gatewayRequestContextKey{}, r.Context()))
		req.Header.Del("Authorization")
		transport.ServeHTTP(w, req)
	}))
	crossOrigin := http.NewCrossOriginProtection()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			http.NotFound(w, r)
			return
		}
		// In addition to Fetch Metadata, compare the Origin's scheme and
		// authority. Do not trust caller-supplied proxy headers.
		scheme := "http"
		if r.TLS != nil {
			scheme = "https"
		}
		origins := r.Header.Values("Origin")
		if crossOrigin.Check(r) != nil || len(origins) > 1 ||
			(len(origins) == 1 && !strings.EqualFold(origins[0], scheme+"://"+r.Host)) {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}

		w.Header().Set("WWW-Authenticate", "Bearer")
		authenticated.ServeHTTP(w, r)
	}), nil
}

func addGatewayTool(server *mcp.Server, op Operation) (err error) {
	// AddTool panics for malformed schemas. Convert invalid plugin contracts
	// into a startup error without exposing schema contents.
	defer func() {
		if recover() != nil {
			err = errors.New("invalid gateway tool schema")
		}
	}()
	server.AddTool(op.Spec, func(ctx context.Context, req *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		args := req.Params.Arguments
		if len(args) == 0 {
			args = json.RawMessage("{}")
		}
		if trimmed := strings.TrimSpace(string(args)); len(trimmed) == 0 || trimmed[0] != '{' || !json.Valid(args) {
			return nil, errors.New("tool arguments must be a JSON object")
		}

		callCtx, cancel := context.WithTimeout(ctx, defaultTimeout)
		defer cancel()
		if requestCtx, ok := ctx.Value(gatewayRequestContextKey{}).(context.Context); ok {
			stop := context.AfterFunc(requestCtx, cancel)
			defer stop()
			if requestCtx.Err() != nil {
				cancel()
			}
		}
		if err := callCtx.Err(); err != nil {
			return nil, err
		}
		result, err := op.Invoke(callCtx, args)
		if callCtx.Err() != nil {
			return nil, callCtx.Err()
		}
		if err != nil || result == nil {
			return nil, errors.New("tool invocation failed")
		}
		return result, nil
	})
	return nil
}

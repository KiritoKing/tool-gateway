// Package main runs a local-first MCP gateway.
package main

import (
	"context"
	"encoding/json"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Operation has a globally unique Spec.Name. Arguments are JSON objects.
type Operation struct {
	Spec   *mcp.Tool
	Invoke func(context.Context, json.RawMessage) (*mcp.CallToolResult, error)
}

type Principal struct {
	Name     string   `yaml:"name"`
	TokenEnv string   `yaml:"token_env"`
	Allow    []string `yaml:"allow"`
}

// Remote is a trusted HTTP MCP endpoint. Tools maps upstream names to
// local names without the plugin prefix. No implicit import of new tools.
type Remote struct {
	URL        string            `yaml:"url"`
	AuthEnv    string            `yaml:"auth_env,omitempty"`
	AuthScheme string            `yaml:"auth_scheme,omitempty"`
	Tools      map[string]string `yaml:"tools"`
}

const defaultTimeout = 20 * time.Second

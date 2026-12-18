package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"

	"github.com/spf13/cobra"
)

// These views deliberately expose declaration metadata only. Plugin configs
// also contain executable arguments, endpoints, and arbitrary instructions.
type cliToolInfo struct {
	Name         string   `json:"name"`
	Plugin       string   `json:"plugin"`
	Kind         string   `json:"kind"`
	Disabled     bool     `json:"disabled"`
	AuthRequired bool     `json:"auth_required"`
	Accounts     []string `json:"accounts"`
	InputFields  []string `json:"input_fields,omitempty"`
	Upstream     string   `json:"upstream,omitempty"`
}

type cliPluginInfo struct {
	Name             string        `json:"name"`
	Disabled         bool          `json:"disabled"`
	Status           string        `json:"status"`
	Tools            []cliToolInfo `json:"tools"`
	HasProbe         bool          `json:"has_probe"`
	HasLogin         bool          `json:"has_login"`
	InteractiveLogin bool          `json:"interactive_login"`
}

type cliStatusInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"`
	OK     bool   `json:"ok"`
}

func cliWriteJSON(cmd *cobra.Command, value any) error {
	return json.NewEncoder(cmd.OutOrStdout()).Encode(value)
}

func cliFindPlugin(c *Config, name string) (*Plugin, error) {
	for i := range c.loaded {
		if c.loaded[i].Name == name {
			return &c.loaded[i], nil
		}
	}
	return nil, errors.New("unknown plugin")
}

func cliPluginState(p Plugin) string {
	if p.Disabled {
		return "disabled"
	}
	return "enabled"
}

func cliDeclaredTools(c *Config, p Plugin) []cliToolInfo {
	tools := make([]cliToolInfo, 0, len(p.Tools))
	add := func(info cliToolInfo) {
		info.Plugin = p.Name
		info.Disabled = p.Disabled
		info.Accounts = []string{}
		for _, account := range c.Accounts {
			if slices.Contains(account.Allow, info.Name) {
				info.Accounts = append(info.Accounts, account.Name)
			}
		}
		tools = append(tools, info)
	}
	for _, d := range p.Tools {
		kind := "cli"
		if d.Get != "" {
			kind = "get"
		}
		fields := []string{}
		if props, ok := d.Input["properties"].(map[string]any); ok {
			for name := range props {
				fields = append(fields, name)
			}
		}
		sort.Strings(fields)
		add(cliToolInfo{
			Name: p.Name + "_" + d.Name, Kind: kind,
			AuthRequired: d.AuthEnv != "", InputFields: fields,
		})
	}
	if p.MCP != nil {
		upstreamNames := make([]string, 0, len(p.MCP.Tools))
		for name := range p.MCP.Tools {
			upstreamNames = append(upstreamNames, name)
		}
		sort.Strings(upstreamNames)
		for _, name := range upstreamNames {
			add(cliToolInfo{
				Name: p.Name + "_" + p.MCP.Tools[name], Kind: "mcp",
				AuthRequired: p.MCP.AuthEnv != "", Upstream: name,
			})
		}
	}
	return tools
}

func cliDescribePlugin(c *Config, p Plugin) cliPluginInfo {
	return cliPluginInfo{
		Name: p.Name, Disabled: p.Disabled, Status: cliPluginState(p),
		Tools: cliDeclaredTools(c, p), HasProbe: p.Health != nil,
		HasLogin: p.Login != "", InteractiveLogin: len(p.LoginArgv) != 0,
	}
}

func cliValidate(cmd *cobra.Command, c *Config, asJSON bool) error {
	if asJSON {
		return cliWriteJSON(cmd, struct {
			Valid    bool `json:"valid"`
			Plugins  int  `json:"plugins"`
			Accounts int  `json:"accounts"`
		}{true, len(c.loaded), len(c.Accounts)})
	}
	_, err := fmt.Fprintf(cmd.OutOrStdout(), "valid: %d plugins, %d accounts\n", len(c.loaded), len(c.Accounts))
	return err
}

func cliListPlugins(cmd *cobra.Command, c *Config, asJSON bool) error {
	plugins := make([]cliPluginInfo, 0, len(c.loaded))
	for _, p := range c.loaded {
		plugins = append(plugins, cliDescribePlugin(c, p))
	}
	if asJSON {
		return cliWriteJSON(cmd, plugins)
	}
	for _, p := range plugins {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s (%d tools)\n", p.Name, p.Status, len(p.Tools)); err != nil {
			return err
		}
	}
	return nil
}

func cliInspectPlugin(cmd *cobra.Command, c *Config, name string, asJSON bool) error {
	p, err := cliFindPlugin(c, name)
	if err != nil {
		return err
	}
	info := cliDescribePlugin(c, *p)
	if asJSON {
		return cliWriteJSON(cmd, info)
	}
	if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s\nprobe: %t\nlogin instructions: %t\ninteractive login: %t\n",
		info.Name, info.Status, info.HasProbe, info.HasLogin, info.InteractiveLogin); err != nil {
		return err
	}
	for _, tool := range info.Tools {
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), tool.Name, tool.Kind); err != nil {
			return err
		}
	}
	return nil
}

func cliListTools(cmd *cobra.Command, c *Config, filter string, asJSON bool) error {
	tools := []cliToolInfo{}
	if filter != "" {
		p, err := cliFindPlugin(c, filter)
		if err != nil {
			return err
		}
		tools = cliDeclaredTools(c, *p)
	} else {
		for _, p := range c.loaded {
			tools = append(tools, cliDeclaredTools(c, p)...)
		}
	}
	if asJSON {
		return cliWriteJSON(cmd, tools)
	}
	for _, tool := range tools {
		// Keep the legacy two-column list output available to scripts.
		if _, err := fmt.Fprintln(cmd.OutOrStdout(), tool.Name, tool.Kind); err != nil {
			return err
		}
	}
	return nil
}

func cliInspectTool(cmd *cobra.Command, c *Config, name string, asJSON bool) error {
	for _, p := range c.loaded {
		for _, tool := range cliDeclaredTools(c, p) {
			if tool.Name != name {
				continue
			}
			if asJSON {
				return cliWriteJSON(cmd, tool)
			}
			_, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s\nplugin: %s (%s)\nauth required: %t\naccounts: %s\ninput fields: %s\n",
				tool.Name, tool.Kind, tool.Plugin, cliPluginState(p), tool.AuthRequired,
				strings.Join(tool.Accounts, ", "), strings.Join(tool.InputFields, ", "))
			return err
		}
	}
	return errors.New("unknown tool")
}

func cliListAccounts(cmd *cobra.Command, c *Config, asJSON bool) error {
	type accountInfo struct {
		Name     string   `json:"name"`
		TokenEnv string   `json:"token_env"`
		Allow    []string `json:"allow"`
	}
	accounts := make([]accountInfo, 0, len(c.Accounts))
	for _, p := range c.Accounts {
		accounts = append(accounts, accountInfo{p.Name, p.TokenEnv, append([]string{}, p.Allow...)})
	}
	if asJSON {
		return cliWriteJSON(cmd, accounts)
	}
	for _, p := range accounts {
		if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%s %s %s\n", p.Name, p.TokenEnv, strings.Join(p.Allow, ", ")); err != nil {
			return err
		}
	}
	return nil
}

func cliStatus(cmd *cobra.Command, c *Config, filter string, asJSON bool) error {
	plugins := c.loaded
	if filter != "" {
		p, err := cliFindPlugin(c, filter)
		if err != nil {
			return err
		}
		plugins = []Plugin{*p}
	}
	results := make([]cliStatusInfo, 0, len(plugins))
	failed := false
	for _, p := range plugins {
		status, ok := p.check()
		results = append(results, cliStatusInfo{p.Name, status, ok})
		if !ok {
			failed = true
		}
		// Preserve the legacy incremental text output during slow probes.
		if !asJSON {
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), p.Name, status); err != nil {
				return err
			}
		}
	}
	if asJSON {
		if err := cliWriteJSON(cmd, results); err != nil {
			return err
		}
	}
	if failed {
		return errors.New("one or more plugins unavailable")
	}
	return nil
}

// Doctor checks local prerequisites without connecting to upstreams or
// invoking configured commands. auth status performs the actual probes.
func cliDoctor(cmd *cobra.Command, c *Config, asJSON bool) error {
	type checkInfo struct {
		Check  string `json:"check"`
		Status string `json:"status"`
		OK     bool   `json:"ok"`
	}
	checks := []checkInfo{{"config", "valid", true}}
	allOK := true
	add := func(name, status string, ok bool) {
		checks = append(checks, checkInfo{name, status, ok})
		allOK = allOK && ok
	}
	if _, err := newHandler(c.Accounts, nil); err != nil {
		add("account_credentials", err.Error(), false)
	} else {
		add("account_credentials", "ready", true)
	}
	for _, p := range c.loaded {
		if p.Disabled {
			add(p.Name, "disabled", true)
			continue
		}
		for _, d := range p.Tools {
			name := p.Name + "_" + d.Name
			if len(d.Argv) > 0 {
				_, err := exec.LookPath(d.Argv[0])
				if err != nil {
					add(name, "command unavailable", false)
				} else {
					add(name, "command available", true)
				}
			}
			if d.AuthEnv != "" {
				if os.Getenv(d.AuthEnv) == "" {
					add(name, "credential unavailable", false)
				} else {
					add(name, "credential configured", true)
				}
			}
		}
		if p.MCP != nil {
			if p.MCP.AuthEnv != "" && !validGatewayToken(os.Getenv(p.MCP.AuthEnv)) {
				add(p.Name, "remote credential unavailable", false)
			} else {
				add(p.Name, "remote configured", true)
			}
		}
	}
	if asJSON {
		if err := cliWriteJSON(cmd, struct {
			OK     bool        `json:"ok"`
			Checks []checkInfo `json:"checks"`
		}{allOK, checks}); err != nil {
			return err
		}
	} else {
		for _, check := range checks {
			if _, err := fmt.Fprintln(cmd.OutOrStdout(), check.Check, check.Status); err != nil {
				return err
			}
		}
	}
	if !allOK {
		return errors.New("one or more prerequisites unavailable")
	}
	return nil
}

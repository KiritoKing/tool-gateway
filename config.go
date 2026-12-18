package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"go.yaml.in/yaml/v4"
)

type Config struct {
	Listen   string      `yaml:"listen"`
	Accounts []Principal `yaml:"accounts"`
	Plugins  []string    `yaml:"plugins"`
	Disabled []string    `yaml:"disabled,omitempty"`
	loaded   []Plugin
}

type Plugin struct {
	Disabled  bool         `yaml:"-"`
	Name      string       `yaml:"name"`
	MCP       *Remote      `yaml:"mcp,omitempty"`
	Tools     []Definition `yaml:"tools,omitempty"`
	Health    *Probe       `yaml:"health,omitempty"`
	Login     string       `yaml:"login,omitempty"`
	LoginArgv []string     `yaml:"login_argv,omitempty"`
	local     []Operation
}

type Probe struct {
	Tool  string         `yaml:"tool"`
	Args  map[string]any `yaml:"args,omitempty"`
	Match string         `yaml:"match,omitempty"`
}

func decodeFile(file string, v any) error {
	b, e := os.ReadFile(file)
	if e != nil {
		return e
	}
	return decodeYAML(file, b, v)
}

func decodeYAML(file string, b []byte, v any) error {
	if yaml.Load(b, v, yaml.WithKnownFields(), yaml.WithUniqueKeys()) != nil {
		return fmt.Errorf("invalid YAML structure in %s", filepath.Base(file))
	}
	return nil
}

func dumpYAML(v any) ([]byte, error) {
	return yaml.Dump(v, yaml.WithIndent(2), yaml.WithCompactSeqIndent(false), yaml.WithLineWidth(-1))
}

func loadConfig(path string) (*Config, error) {
	b, e := os.ReadFile(path)
	if e != nil {
		return nil, e
	}
	return parseConfig(path, b)
}

func parseConfig(path string, data []byte) (*Config, error) {
	c := &Config{Listen: "127.0.0.1:8787"}
	if err := decodeYAML(path, data, c); err != nil {
		return nil, err
	}
	if len(c.Accounts) == 0 || len(c.Plugins) == 0 || c.Listen == "" {
		return nil, errors.New("expected accounts, plugins and a listen address")
	}
	names := map[string]bool{}
	catalog := map[string]string{}
	secretNames := map[string]bool{}
	for _, file := range c.Plugins {
		if !filepath.IsLocal(file) {
			return nil, errors.New("expected a relative plugin file")
		}
		var p Plugin
		if err := decodeFile(filepath.Join(filepath.Dir(path), file), &p); err != nil {
			return nil, err
		}
		if !ident.MatchString(p.Name) || strings.HasSuffix(p.Name, "_") || names[p.Name] || len(p.Tools) == 0 && p.MCP == nil {
			return nil, errors.New("empty, duplicate or invalid plugin")
		}
		if len(p.LoginArgv) > 0 && p.LoginArgv[0] == "" {
			return nil, errors.New("expected login executable")
		}
		names[p.Name] = true
		p.Disabled = slices.Contains(c.Disabled, p.Name)
		add := func(k string) error {
			if !validGatewayToolName(k) || catalog[k] != "" {
				return errors.New("invalid or duplicate tool name")
			}
			catalog[k] = p.Name
			return nil
		}
		for _, d := range p.Tools {
			op, err := d.compile(p.Name)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
			if err = add(op.Spec.Name); err != nil {
				return nil, err
			}
			p.local = append(p.local, op)
			secretNames[d.AuthEnv] = true
		}
		if r := p.MCP; r != nil {
			if err := r.validate(p.Name); err != nil {
				return nil, fmt.Errorf("%s: %w", p.Name, err)
			}
			secretNames[r.AuthEnv] = true
			for _, alias := range r.Tools {
				if err := add(p.Name + "_" + alias); err != nil {
					return nil, err
				}
			}
		}
		if h := p.Health; h != nil {
			if _, err := regexp.Compile(h.Match); err != nil || catalog[p.Name+"_"+h.Tool] != p.Name {
				return nil, errors.New("invalid probe")
			}
		}
		c.loaded = append(c.loaded, p)
	}
	for _, name := range c.Disabled {
		if !names[name] {
			return nil, errors.New("unknown or duplicate disabled plugin")
		}
		delete(names, name)
	}
	accounts := map[string]bool{}
	for _, a := range c.Accounts {
		if !ident.MatchString(a.Name) || accounts[a.Name] || !ident.MatchString(a.TokenEnv) || secretNames[a.TokenEnv] {
			return nil, errors.New("invalid account or reused credential reference")
		}
		accounts[a.Name] = true
		secretNames[a.TokenEnv] = true
		seen := map[string]bool{}
		for _, k := range a.Allow {
			if catalog[k] == "" || seen[k] {
				return nil, fmt.Errorf("%s: unknown or duplicate grant", a.Name)
			}
			seen[k] = true
		}
	}
	return c, nil
}

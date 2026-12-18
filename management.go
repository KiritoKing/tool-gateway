package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"syscall"

	"github.com/google/renameio/v2"
	"github.com/spf13/cobra"
	"go.yaml.in/yaml/v4"
)

// Management edits are local and preview-only unless --apply is explicit.
// They never change an upstream service or the running gateway.
func addManagementCommands(plugin, account, imports *cobra.Command, path *string, asJSON *bool) {
	edit := func(parent *cobra.Command, use, short string, n int) *cobra.Command {
		var apply bool
		cmd := &cobra.Command{Use: use, Short: short, Args: cobra.ExactArgs(n), RunE: func(cmd *cobra.Command, args []string) error {
			env, _ := cmd.Flags().GetString("token-env")
			if err := editConfig(*path, cmd.Name(), args, env, apply); err != nil {
				return err
			}
			if *asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"action": cmd.Name(), "target": args[0], "applied": apply, "arguments": args})
			}
			state := "preview (pass --apply to write)"
			if apply {
				state = "saved (reload to activate)"
			}
			cmd.Printf("%s %s %s: %s\n", parent.Name(), cmd.Name(), strings.Join(args, " "), state)
			return nil
		}}
		cmd.Flags().BoolVar(&apply, "apply", false, "atomically replace the validated local config (default: preview)")
		parent.AddCommand(cmd)
		return cmd
	}
	edit(plugin, "add FILE", "Register a plugin file relative to the config directory", 1)
	edit(plugin, "remove NAME", "Unregister a plugin without deleting its file (revoke grants first)", 1)
	edit(plugin, "enable NAME", "Restore a plugin and its existing grants", 1)
	edit(plugin, "disable NAME", "Hide a plugin without dropping its grants", 1)
	create := edit(account, "create NAME", "Create an account with no permissions", 1)
	create.Flags().String("token-env", "", "environment variable name, never the credential")
	_ = create.MarkFlagRequired("token-env")
	edit(account, "grant ACCOUNT TOOL", "Allow one exact tool name", 2)
	edit(account, "revoke ACCOUNT TOOL", "Revoke one exact tool name", 2)
	imports.AddCommand(mcpImportCommand(asJSON))
}

func mcpImportCommand(asJSON *bool) *cobra.Command {
	var name string
	var mappings []string
	var r Remote
	cmd := &cobra.Command{Use: "mcp URL", Short: "Check selected upstream tools and emit a plugin without enabling it", Args: cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			r.URL = args[0]
			r.Tools = map[string]string{}
			for _, pair := range mappings {
				source, alias, ok := strings.Cut(pair, "=")
				if !ok {
					alias = source
				}
				if _, exists := r.Tools[source]; exists {
					return errors.New("repeated source")
				}
				r.Tools[source] = alias
			}
			_, closeRemote, err := remoteOps(cmd.Context(), name, r)
			if err != nil {
				return err
			}
			closeRemote()
			if *asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{"name": name, "tools": r.Tools})
			}
			b, err := dumpYAML(Plugin{Name: name, MCP: &r})
			if err != nil {
				return err
			}
			_, err = cmd.OutOrStdout().Write(b)
			return err
		}}
	cmd.Flags().StringVar(&name, "name", "", "plugin name")
	cmd.Flags().StringArrayVar(&mappings, "tool", nil, "upstream[=alias], repeat to include more tools")
	cmd.Flags().StringVar(&r.AuthEnv, "auth-env", "", "credential environment variable name")
	cmd.Flags().StringVar(&r.AuthScheme, "auth-scheme", "", "Bearer (default) or Sentry-Bearer")
	_ = cmd.MarkFlagRequired("name")
	_ = cmd.MarkFlagRequired("tool")
	return cmd
}

func editConfig(path, action string, args []string, env string, apply bool) error {
	before, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	cfg, err := parseConfig(path, before)
	if err != nil {
		return err
	}
	var doc yaml.Node
	if yaml.Load(before, &doc) != nil || len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode || hasReferences(&doc) {
		return errors.New("edits require a plain mapping without YAML aliases or merges")
	}
	if err = changeConfig(doc.Content[0], cfg, action, args, env); err != nil {
		return err
	}
	out, err := dumpYAML(&doc)
	if err != nil {
		return err
	}
	if _, err = parseConfig(path, out); err != nil {
		return err
	}
	if !apply {
		return nil
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err = syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return err
	}
	info, err := f.Stat()
	if err != nil {
		return err
	}
	now, err := os.Lstat(path)
	if err != nil || !now.Mode().IsRegular() || !os.SameFile(info, now) {
		return errors.New("expected an unchanged regular file, not a symlink")
	}
	current, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, current) {
		return errors.New("config changed during edit, retry")
	}
	return renameio.WriteFile(path, out, info.Mode().Perm())
}

func hasReferences(n *yaml.Node) bool {
	return n.Kind == yaml.AliasNode || n.ShortTag() == "!!merge" || slices.ContainsFunc(n.Content, hasReferences)
}

// Modify only the selected sequence. Preserve nearby comments and field order.
func sequence(owner *yaml.Node, key string) (*yaml.Node, error) {
	for i := 0; i < len(owner.Content); i += 2 {
		if owner.Content[i].Value == key {
			v := owner.Content[i+1]
			if v.Kind != yaml.SequenceNode {
				return nil, fmt.Errorf("expected %s to be a sequence", key)
			}
			return v, nil
		}
	}
	node := &yaml.Node{Kind: yaml.SequenceNode}
	owner.Content = append(owner.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: key}, node)
	return node, nil
}

func changeConfig(root *yaml.Node, c *Config, action string, args []string, env string) error {
	name := args[0]
	owner, key, value := root, "plugins", name
	switch action {
	case "add":
	case "remove", "enable", "disable":
		idx := slices.IndexFunc(c.loaded, func(p Plugin) bool { return p.Name == name })
		if idx < 0 {
			return errors.New("unknown plugin")
		}
		if action == "remove" {
			if c.loaded[idx].Disabled {
				if err := changeConfig(root, c, "enable", args, ""); err != nil {
					return err
				}
			}
			value = c.Plugins[idx]
		} else {
			key = "disabled"
		}
	case "create":
		key = "accounts"
	case "grant", "revoke":
		idx := slices.IndexFunc(c.Accounts, func(a Principal) bool { return a.Name == name })
		if idx < 0 {
			return errors.New("unknown account")
		}
		accounts, err := sequence(root, "accounts")
		if err != nil {
			return err
		}
		owner, key, value = accounts.Content[idx], "allow", args[1]
	default:
		return errors.New("unknown edit")
	}
	list, err := sequence(owner, key)
	if err != nil {
		return err
	}
	if action == "create" {
		var node yaml.Node
		if err = node.Encode(Principal{Name: name, TokenEnv: env, Allow: []string{}}); err != nil {
			return err
		}
		list.Content = append(list.Content, &node)
		return nil
	}
	idx := slices.IndexFunc(list.Content, func(n *yaml.Node) bool { return n.Value == value })
	if action == "remove" || action == "enable" || action == "revoke" {
		if idx < 0 {
			return errors.New("entry is not present")
		}
		list.Content = slices.Delete(list.Content, idx, idx+1)
	} else {
		if idx >= 0 {
			return errors.New("entry already present")
		}
		list.Content = append(list.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: value})
	}
	return nil
}

package main

import (
	_ "embed"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"strings"

	"github.com/spf13/cobra"
)

//go:embed VERSION
var embeddedVersion string

var gatewayVersion = strings.TrimSpace(embeddedVersion)

func run(argv []string) error {
	root := newGatewayCommand()
	root.SetArgs(normalizeGatewayArgs(root, argv))
	return root.Execute()
}

func newGatewayCommand() *cobra.Command {
	var configPath string
	var jsonOutput, verbose bool

	root := &cobra.Command{
		Use:           "gateway",
		Short:         "Local-first MCP tool gateway",
		Version:       gatewayVersion,
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          cobra.NoArgs,
		RunE:          func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
		PersistentPreRun: func(cmd *cobra.Command, _ []string) {
			if verbose {
				logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelDebug}))
				logger.Debug("gateway command", "command", cmd.CommandPath())
			}
		},
	}
	root.SetVersionTemplate("{{.Version}}\n")
	root.PersistentFlags().StringVar(&configPath, "config", "gateway.yaml", "configuration path")
	root.PersistentFlags().BoolVar(&jsonOutput, "json", false, "output JSON for supported commands")
	root.PersistentFlags().BoolVar(&verbose, "verbose", false, "enable diagnostic logging")

	// Configured commands share the same loading/error path. Commands such as
	// import and version deliberately have no dependency on an existing config.
	configCommand := func(use, short string, args cobra.PositionalArgs, action func(*cobra.Command, *Config, []string) error) *cobra.Command {
		return &cobra.Command{Use: use, Short: short, Args: args, RunE: func(cmd *cobra.Command, argv []string) error {
			c, err := loadConfig(configPath)
			if err != nil {
				return err
			}
			if verbose {
				logger := slog.New(slog.NewTextHandler(cmd.ErrOrStderr(), &slog.HandlerOptions{Level: slog.LevelDebug}))
				logger.Debug("configuration loaded", "plugins", len(c.loaded), "accounts", len(c.Accounts))
			}
			return action(cmd, c, argv)
		}}
	}

	serveCmd := configCommand("serve", "Run the MCP gateway", cobra.NoArgs,
		func(_ *cobra.Command, c *Config, _ []string) error { return serve(configPath, c) })
	validateCmd := configCommand("validate", "Validate configuration", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error { return cliValidate(cmd, c, jsonOutput) })

	var listPlugin, statusPlugin, loginPlugin string
	var legacyLoginRun bool
	listCmd := configCommand("list", "List declared tools (legacy command)", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error {
			return cliListTools(cmd, c, listPlugin, jsonOutput)
		})
	listCmd.Hidden = true
	listCmd.Flags().StringVar(&listPlugin, "plugin", "", "select one plugin")
	statusCmd := configCommand("status", "Check plugin status (legacy command)", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error {
			return cliStatus(cmd, c, statusPlugin, jsonOutput)
		})
	statusCmd.Hidden = true
	statusCmd.Flags().StringVar(&statusPlugin, "plugin", "", "select one plugin")
	loginCmd := configCommand("login", "Show or execute plugin login (legacy command)", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error {
			if loginPlugin == "" {
				return errors.New("select a plugin with --plugin")
			}
			return cliLogin(cmd, c, loginPlugin, legacyLoginRun)
		})
	loginCmd.Hidden = true
	loginCmd.Flags().StringVar(&loginPlugin, "plugin", "", "select one plugin")
	loginCmd.Flags().BoolVar(&legacyLoginRun, "run", false, "execute the configured login command")

	var legacyFile, legacyName, legacyOperation string
	legacyImport := &cobra.Command{
		Use:    "import-openapi",
		Hidden: true,
		Short:  "Import a local OpenAPI operation (legacy command)",
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			return cliImportOpenAPI(cmd, legacyFile, legacyName, legacyOperation)
		},
	}
	legacyImport.Flags().StringVar(&legacyFile, "file", "", "local OpenAPI file")
	legacyImport.Flags().StringVar(&legacyName, "name", "", "plugin name")
	legacyImport.Flags().StringVar(&legacyOperation, "operation", "", "GET operation ID")
	_ = legacyImport.MarkFlagRequired("file")
	_ = legacyImport.MarkFlagRequired("name")
	_ = legacyImport.MarkFlagRequired("operation")

	group := func(use, short string) *cobra.Command {
		return &cobra.Command{Use: use, Short: short, Args: cobra.NoArgs,
			RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() }}
	}
	pluginCmd := group("plugin", "Manage plugins")
	pluginCmd.AddCommand(
		configCommand("list", "List configured plugins", cobra.NoArgs,
			func(cmd *cobra.Command, c *Config, _ []string) error { return cliListPlugins(cmd, c, jsonOutput) }),
		configCommand("inspect NAME", "Inspect a configured plugin", cobra.ExactArgs(1),
			func(cmd *cobra.Command, c *Config, args []string) error {
				return cliInspectPlugin(cmd, c, args[0], jsonOutput)
			}),
	)

	toolCmd := group("tool", "Inspect declared tools")
	var toolPlugin string
	toolList := configCommand("list", "List declared tools", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error {
			return cliListTools(cmd, c, toolPlugin, jsonOutput)
		})
	toolList.Flags().StringVar(&toolPlugin, "plugin", "", "select one plugin")
	toolCmd.AddCommand(toolList, configCommand("inspect NAME", "Inspect a declared tool by its full name", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *Config, args []string) error {
			return cliInspectTool(cmd, c, args[0], jsonOutput)
		}))

	accountCmd := group("account", "Manage service accounts")
	accountCmd.AddCommand(configCommand("list", "List service accounts and grants", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error { return cliListAccounts(cmd, c, jsonOutput) }))

	authCmd := group("auth", "Manage plugin authentication")
	var authLoginRun bool
	authLogin := configCommand("login NAME", "Show or execute plugin login", cobra.ExactArgs(1),
		func(cmd *cobra.Command, c *Config, args []string) error {
			return cliLogin(cmd, c, args[0], authLoginRun)
		})
	authLogin.Flags().BoolVar(&authLoginRun, "run", false, "execute the configured login command")
	authCmd.AddCommand(authLogin, configCommand("status [NAME]", "Check plugin status", cobra.MaximumNArgs(1),
		func(cmd *cobra.Command, c *Config, args []string) error {
			name := ""
			if len(args) != 0 {
				name = args[0]
			}
			return cliStatus(cmd, c, name, jsonOutput)
		}))

	importCmd := group("import", "Import tool definitions")
	var importName, importOperation string
	openAPICmd := &cobra.Command{
		Use:   "openapi FILE",
		Short: "Import a public GET from a local OpenAPI file",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			return cliImportOpenAPI(cmd, args[0], importName, importOperation)
		},
	}
	openAPICmd.Flags().StringVar(&importName, "name", "", "plugin name")
	openAPICmd.Flags().StringVar(&importOperation, "operation", "", "GET operation ID")
	_ = openAPICmd.MarkFlagRequired("name")
	_ = openAPICmd.MarkFlagRequired("operation")
	importCmd.AddCommand(openAPICmd)

	doctorCmd := configCommand("doctor", "Check configuration and local prerequisites", cobra.NoArgs,
		func(cmd *cobra.Command, c *Config, _ []string) error { return cliDoctor(cmd, c, jsonOutput) })

	versionCmd := &cobra.Command{
		Use:   "version",
		Short: "Print the gateway version",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			_, err := fmt.Fprintln(cmd.OutOrStdout(), gatewayVersion)
			return err
		},
	}
	addManagementCommands(pluginCmd, accountCmd, importCmd, &configPath, &jsonOutput)
	root.AddCommand(serveCmd, validateCmd, listCmd, statusCmd, loginCmd, legacyImport,
		pluginCmd, toolCmd, accountCmd, authCmd, importCmd, doctorCmd, versionCmd)
	return root
}

// Only rewrite recognized legacy flag tokens, never a flag's following value
// or any arguments after the end-of-options marker. This also recognizes new
// flags registered by management commands when deciding which values to skip.
func normalizeGatewayArgs(root *cobra.Command, argv []string) []string {
	out := append([]string{}, argv...)
	for i := 0; i < len(out); i++ {
		token := out[i]
		if token == "--" {
			break
		}
		if len(token) < 2 || token[0] != '-' {
			continue
		}
		nameValue := strings.TrimPrefix(strings.TrimPrefix(token, "-"), "-")
		name, _, hasValue := strings.Cut(nameValue, "=")
		if !strings.HasPrefix(token, "--") {
			switch name {
			case "config", "plugin", "file", "operation", "name", "run", "help":
				out[i] = "-" + token
			default:
				continue
			}
		}
		if !hasValue && cliFlagTakesValue(root, name) && i+1 < len(out) {
			i++
		}
	}
	return out
}

func cliFlagTakesValue(cmd *cobra.Command, name string) bool {
	if f := cmd.PersistentFlags().Lookup(name); f != nil {
		return f.NoOptDefVal == ""
	}
	if f := cmd.Flags().Lookup(name); f != nil {
		return f.NoOptDefVal == ""
	}
	for _, child := range cmd.Commands() {
		if cliFlagTakesValue(child, name) {
			return true
		}
	}
	return false
}

func cliLogin(cmd *cobra.Command, c *Config, name string, execute bool) error {
	p, err := cliFindPlugin(c, name)
	if err != nil {
		return err
	}
	if !execute {
		if p.Login == "" {
			return errors.New("plugin has no login instructions")
		}
		_, err := fmt.Fprintln(cmd.OutOrStdout(), p.Login)
		return err
	}
	if p.Disabled {
		return errors.New("cannot execute login for a disabled plugin")
	}
	if len(p.LoginArgv) == 0 {
		return errors.New("no interactive login configured")
	}
	proc := exec.Command(p.LoginArgv[0], p.LoginArgv[1:]...)
	proc.Env = commandEnv()
	proc.Stdin, proc.Stdout, proc.Stderr = cmd.InOrStdin(), cmd.OutOrStdout(), cmd.ErrOrStderr()
	return proc.Run()
}

func cliImportOpenAPI(cmd *cobra.Command, file, name, operation string) error {
	if file == "" || name == "" || operation == "" {
		return errors.New("expected file, plugin name and operation ID")
	}
	data, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	out, err := importOpenAPI(data, name, operation)
	if err != nil {
		return err
	}
	_, err = cmd.OutOrStdout().Write(out)
	return err
}

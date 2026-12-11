package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/daemon"
)

// serverName is the name under which tgmcp is registered in MCP clients.
const serverName = "telegram"

// tokenPlaceholder stands for the secret of an access token in the HTTP
// configuration.
const tokenPlaceholder = "<TOKEN>"

// configTargets are the clients `tgmcp config` knows, in display order.
var configTargets = []string{"claude-code", "claude-desktop", "cursor", "http"}

func (a *app) configCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "config [" + strings.Join(configTargets, "|") + "]",
		Short: "Print the configuration to paste into an MCP client",
		Long: `Print ready-to-paste MCP client configuration.

Without an argument, all of it. With a client name, only its configuration
goes to stdout (the explanations go to stderr), so it can be redirected:

  tgmcp config cursor > ~/.cursor/mcp.json

claude-code, claude-desktop and cursor run "tgmcp stdio" on this machine and
need no token. "http" is for clients that connect to the HTTP endpoint with an
access token (see "tgmcp token create").`,
		Args:      args(cobra.MaximumNArgs(1)),
		ValidArgs: configTargets,
		RunE: func(cmd *cobra.Command, argv []string) error {
			targets := configTargets
			if len(argv) == 1 {
				target := strings.ToLower(argv[0])
				if !slices.Contains(configTargets, target) {
					return usagef("unknown client %q: choose one of %s", argv[0], strings.Join(configTargets, ", "))
				}
				targets = []string{target}
			}
			return a.runConfig(cmd.Context(), targets)
		},
	}
}

// snippet is the configuration for one client: what to paste, and where.
type snippet struct {
	title string
	// body is the configuration itself.
	body string
	// notes say where it goes and what else to do.
	notes []string
}

func (a *app) runConfig(ctx context.Context, targets []string) error {
	paths, err := a.paths()
	if err != nil {
		return err
	}
	command, err := a.stdioCommandLine(paths)
	if err != nil {
		return err
	}

	var snippets []snippet
	for _, target := range targets {
		switch target {
		case "claude-code":
			snippets = append(snippets, snippet{
				title: "Claude Code",
				body:  "claude mcp add --scope user " + serverName + " -- " + shellJoin(command),
				notes: []string{
					"Run this command once. --scope user makes the server available in all your projects.",
				},
			})
		case "claude-desktop":
			snippets = append(snippets, snippet{
				title: "Claude Desktop",
				body:  stdioJSON(command),
				notes: []string{
					"Merge this into claude_desktop_config.json (Settings > Developer > Edit Config), then restart Claude Desktop.",
					"macOS:   ~/Library/Application Support/Claude/claude_desktop_config.json",
					`Windows: %APPDATA%\Claude\claude_desktop_config.json`,
				},
			})
		case "cursor":
			snippets = append(snippets, snippet{
				title: "Cursor",
				body:  stdioJSON(command),
				notes: []string{
					"Merge this into ~/.cursor/mcp.json (all projects) or .cursor/mcp.json (one project).",
				},
			})
		case "http":
			endpoint, running := a.httpEndpoint(ctx, paths)
			notes := []string{
				"For MCP clients that connect over HTTP (Streamable HTTP).",
				"Create a token with `tgmcp token create --name NAME --access read` and put its secret in place of " + tokenPlaceholder + ".",
				"Claude Code: claude mcp add --transport http " + serverName + " " + endpoint +
					` --header "Authorization: Bearer ` + tokenPlaceholder + `"`,
			}
			if !running {
				notes = append(notes, "tgmcp is not running: the URL is the default one. Start it with `tgmcp` and run this command again.")
			}
			if isLoopbackURL(endpoint) {
				notes = append(notes, "This URL works on this machine only. For clients elsewhere, publish tgmcp behind a reverse proxy with TLS and use https://<your-host>/mcp.")
			}
			snippets = append(snippets, snippet{title: "HTTP clients", body: httpJSON(endpoint), notes: notes})
		}
	}

	// One client: the configuration alone on stdout, so that it can be
	// redirected to a file.
	if len(snippets) == 1 {
		s := snippets[0]
		fmt.Fprintf(a.stderr, "# %s\n", s.title)
		for _, note := range s.notes {
			fmt.Fprintf(a.stderr, "# %s\n", note)
		}
		fmt.Fprintln(a.stdout, s.body)
		return nil
	}
	for i, s := range snippets {
		if i > 0 {
			fmt.Fprintln(a.stdout)
		}
		fmt.Fprintf(a.stdout, "# %s\n", s.title)
		for _, note := range s.notes {
			fmt.Fprintf(a.stdout, "# %s\n", note)
		}
		fmt.Fprintf(a.stdout, "\n%s\n", s.body)
	}
	return nil
}

// stdioCommandLine returns the command an MCP client runs: the absolute path
// of this binary and "stdio", with the data directory if it is not the one
// tgmcp would find by itself. The client does not run with the environment of
// this shell, so a directory from $TGMCP_HOME is spelled out too.
func (a *app) stdioCommandLine(paths config.Paths) ([]string, error) {
	exe, err := a.executable()
	if err != nil {
		return nil, fmt.Errorf("locate the tgmcp binary: %w", err)
	}
	exe, err = filepath.Abs(exe)
	if err != nil {
		return nil, fmt.Errorf("locate the tgmcp binary: %w", err)
	}
	command := []string{exe}
	if !isDefaultHome(paths.Home) {
		command = append(command, "--data-dir", paths.Home)
	}
	return append(command, "stdio"), nil
}

func isDefaultHome(home string) bool {
	userHome, err := os.UserHomeDir()
	if err != nil {
		return false
	}
	return filepath.Clean(home) == filepath.Join(userHome, config.DirName)
}

// httpEndpoint returns the MCP URL of the running daemon, or the default one
// if none runs: printing configuration does not start a daemon.
func (a *app) httpEndpoint(ctx context.Context, paths config.Paths) (endpoint string, running bool) {
	rt, err := daemon.ReadRuntime(ctx, paths)
	if err != nil {
		return "http://" + config.DefaultListen + "/mcp", false
	}
	if status, err := rt.Client().Status(ctx); err == nil {
		return remoteEndpoint(status, mcpEndpoint(rt)), true
	}
	return mcpEndpoint(rt), true
}

// stdioJSON is the "mcpServers" configuration shared by Claude Desktop,
// Cursor and most other clients.
func stdioJSON(command []string) string {
	return marshalConfig(map[string]any{
		"command": command[0],
		"args":    command[1:],
	})
}

func httpJSON(endpoint string) string {
	return marshalConfig(map[string]any{
		"type":    "http",
		"url":     endpoint,
		"headers": map[string]string{"Authorization": "Bearer " + tokenPlaceholder},
	})
}

func marshalConfig(server map[string]any) string {
	data, err := json.MarshalIndent(map[string]any{
		"mcpServers": map[string]any{serverName: server},
	}, "", "  ")
	if err != nil {
		// Maps of strings always encode.
		panic("cli: encode client configuration: " + err.Error())
	}
	return string(data)
}

// shellJoin joins a command line for a POSIX shell, quoting the words that
// need it.
func shellJoin(words []string) string {
	quoted := make([]string, len(words))
	for i, w := range words {
		quoted[i] = shellQuote(w)
	}
	return strings.Join(quoted, " ")
}

func shellQuote(s string) string {
	safe := s != ""
	for _, c := range s {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || strings.ContainsRune("/._-=:@%+,", c)) {
			safe = false
		}
	}
	if safe {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

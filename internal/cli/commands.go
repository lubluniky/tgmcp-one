package cli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/lubluniky/tgmcp-one/internal/bridge"
	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/daemon"
)

// stopTimeout bounds `tgmcp stop`: a little more than the daemon gives its
// requests to finish.
const stopTimeout = 20 * time.Second

func (a *app) openCommand() *cobra.Command {
	var printOnly bool
	cmd := &cobra.Command{
		Use:     "open",
		Aliases: []string{"ui", "settings", "login"},
		Short:   "Open the admin UI in the browser (the default command)",
		Long: `Start tgmcp in the background if it is not running, and open the admin UI
in the browser, signed in through a one-time link.

On a machine without a browser, e.g. over SSH, use --print and open the link
yourself.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runOpen(cmd.Context(), printOnly)
		},
	}
	cmd.Flags().BoolVar(&printOnly, "print", false, "print the one-time login link instead of opening a browser")
	return cmd
}

func (a *app) runOpen(ctx context.Context, printOnly bool) error {
	paths, rt, err := a.daemon(ctx)
	if err != nil {
		return err
	}
	link, err := rt.Client().LoginLink(ctx)
	if err != nil {
		return fmt.Errorf("create a login link: %w", err)
	}
	if printOnly {
		fmt.Fprintln(a.stdout, link.URL)
		fmt.Fprintf(a.stderr, "One-time link to the tgmcp admin UI, valid for %s.\n", validFor(link.ExpiresAt))
		return nil
	}
	// The link signs in whoever opens it first, and the arguments of a
	// process are visible to every user of the machine: the browser gets the
	// path of a private launcher file, not the link.
	if err := daemon.OpenLoginLink(paths, link.URL, a.openFile); err != nil {
		fmt.Fprintf(a.stdout, "No browser could be opened. Open this one-time link (valid for %s) to sign in:\n  %s\n",
			validFor(link.ExpiresAt), link.URL)
		return nil
	}
	fmt.Fprintf(a.stdout, "Opened the tgmcp admin UI in your browser: %s\n", rt.URL)
	return nil
}

// validFor describes how long a login link lasts.
func validFor(expires time.Time) string {
	left := time.Until(expires)
	switch {
	case expires.IsZero() || left <= 0:
		return "a short time"
	case left >= 90*time.Second:
		return fmt.Sprintf("%d minutes", int(left.Round(time.Minute).Minutes()))
	default:
		return fmt.Sprintf("%d seconds", int(left.Round(time.Second).Seconds()))
	}
}

func (a *app) serveCommand() *cobra.Command {
	var (
		listen    string
		noBrowser bool
	)
	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Run the tgmcp daemon in the foreground",
		Long: `Run the tgmcp daemon in the foreground, for servers, containers and
service managers. It logs to stderr and stops on SIGINT or SIGTERM.

When started from a terminal it opens the admin UI in the browser, unless
--no-browser is given.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := a.paths()
			if err != nil {
				return err
			}
			err = daemon.Run(cmd.Context(), daemon.Options{
				Paths:       paths,
				Listen:      listen,
				OpenBrowser: !noBrowser && a.interactive(),
				Version:     Version,
				Logger:      daemon.NewLogger(a.stderr),
				Stdout:      a.stdout,
			})
			if errors.Is(err, daemon.ErrAlreadyRunning) {
				return codedError{exitAlreadyRunning, fmt.Errorf("%w (see `tgmcp status`, stop it with `tgmcp stop`)", err)}
			}
			return err
		},
	}
	cmd.Flags().StringVar(&listen, "listen", "",
		"listen address (default $"+config.EnvListen+", the setting, or "+config.DefaultListen+")")
	cmd.Flags().BoolVar(&noBrowser, "no-browser", false, "do not open the admin UI in the browser")
	return cmd
}

func (a *app) stdioCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "stdio",
		Short: "Run as an MCP stdio server (for MCP clients)",
		Long: `Serve MCP on stdin/stdout: this is the command an MCP client runs.

It is a thin proxy to the tgmcp daemon, which is started in the background if
needed. Diagnostics go to stderr.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			paths, rt, err := a.daemon(ctx)
			if err != nil {
				return err
			}
			return bridge.Run(ctx, bridge.Options{
				Endpoint: mcpEndpoint(rt),
				Token:    rt.LocalToken,
				// That the daemon answered a moment ago says nothing about
				// who listens on its port when a message is sent, maybe
				// hours from now: the bridge has the endpoint prove that it
				// knows this secret on the connection of every message.
				AdminSecret: rt.AdminSecret,
				In:          a.stdin,
				Out:         a.stdout,
				Logger:      daemon.NewLogger(a.stderr),
				// A daemon that was restarted has new secrets and maybe a
				// new port.
				Refresh: func(ctx context.Context) (string, string, string, error) {
					rt, err := a.ensureRunning(ctx, paths)
					if err != nil {
						return "", "", "", err
					}
					return mcpEndpoint(rt), rt.LocalToken, rt.AdminSecret, nil
				},
			})
		},
	}
	// stdout belongs to JSON-RPC: even the help of this command goes to stderr.
	cmd.SetOut(a.stderr)
	return cmd
}

func mcpEndpoint(rt *daemon.Runtime) string {
	return strings.TrimRight(rt.URL, "/") + "/mcp"
}

func (a *app) statusCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "status",
		Short: "Show whether tgmcp runs, its URLs and the accounts",
		Long: `Show the state of the tgmcp daemon and of its Telegram accounts.

The exit status is 0 if the daemon runs and 3 if it does not.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			return a.runStatus(cmd.Context(), asJSON)
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// statusOutput is the JSON form of `tgmcp status`.
type statusOutput struct {
	Running bool   `json:"running"`
	DataDir string `json:"data_dir"`
	*core.StatusResponse
}

func (a *app) runStatus(ctx context.Context, asJSON bool) error {
	paths, err := a.paths()
	if err != nil {
		return err
	}
	rt, err := daemon.ReadRuntime(ctx, paths)
	if errors.Is(err, daemon.ErrNotRunning) {
		if asJSON {
			if err := writeJSON(a.stdout, statusOutput{DataDir: paths.Home}); err != nil {
				return err
			}
		} else {
			fmt.Fprintf(a.stdout, "tgmcp is not running (data directory %s).\nStart it with `tgmcp`, or in the foreground with `tgmcp serve`.\n", paths.Home)
		}
		return codedError{code: exitNotRunning}
	}
	if err != nil {
		return err
	}
	status, err := rt.Client().Status(ctx)
	if err != nil {
		return err
	}
	if asJSON {
		return writeJSON(a.stdout, statusOutput{Running: true, DataDir: paths.Home, StatusResponse: status})
	}

	fmt.Fprintf(a.stdout, "tgmcp %s is running (pid %d, up %s)\n", status.Version, status.PID, uptime(status.StartedAt))
	fmt.Fprintf(a.stdout, "  Admin UI:        %s  (sign in with `tgmcp open`)\n", status.URL)
	fmt.Fprintf(a.stdout, "  MCP endpoint:    %s\n", status.MCPURL)
	if status.PublicMCPURL != "" {
		fmt.Fprintf(a.stdout, "  Public endpoint: %s\n", status.PublicMCPURL)
	}
	fmt.Fprintf(a.stdout, "  Data directory:  %s\n", paths.Home)
	if status.CredentialsSet {
		fmt.Fprintln(a.stdout, "  Telegram API credentials: configured")
	} else {
		fmt.Fprintln(a.stdout, "  Telegram API credentials: not set. Run `tgmcp open` and enter the api_id and api_hash from https://my.telegram.org/apps")
	}

	fmt.Fprintln(a.stdout)
	if len(status.Accounts) == 0 {
		fmt.Fprintln(a.stdout, "No Telegram accounts yet. Run `tgmcp open` to sign in.")
		return nil
	}
	fmt.Fprintf(a.stdout, "Accounts (%d of %d):\n", len(status.Accounts), core.MaxAccounts)
	table := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
	fmt.Fprintln(table, "  ID\tNAME\tUSERNAME\tSTATE\tNOTES")
	for _, acc := range status.Accounts {
		username := "-"
		if acc.Username != "" {
			username = "@" + acc.Username
		}
		fmt.Fprintf(table, "  %s\t%s\t%s\t%s\t%s\n", acc.ID, acc.DisplayName(), username, acc.State, accountNotes(acc))
	}
	return table.Flush()
}

// accountNotes lists what is special about an account.
func accountNotes(acc core.AccountInfo) string {
	var notes []string
	if acc.IsDefault {
		notes = append(notes, "default")
	}
	if acc.ReadOnly {
		notes = append(notes, "read-only")
	}
	if acc.Frozen {
		notes = append(notes, "frozen by Telegram")
	}
	if acc.Error != "" {
		notes = append(notes, acc.Error)
	}
	if len(notes) == 0 {
		return "-"
	}
	return strings.Join(notes, ", ")
}

// uptime formats the time since start in at most two units.
func uptime(since time.Time) string {
	d := time.Since(since)
	switch {
	case since.IsZero() || d < 0:
		return "unknown"
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh %dm", int(d.Hours()), int(d.Minutes())%60)
	default:
		return fmt.Sprintf("%dd %dh", int(d.Hours())/24, int(d.Hours())%24)
	}
}

func writeJSON(w io.Writer, v any) error {
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}

func (a *app) stopCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "stop",
		Short: "Stop the tgmcp daemon",
		Args:  args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			paths, err := a.paths()
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), stopTimeout)
			defer cancel()
			err = daemon.Stop(ctx, paths)
			switch {
			case errors.Is(err, daemon.ErrNotRunning):
				fmt.Fprintln(a.stdout, "tgmcp is not running.")
				return nil
			case err != nil:
				return err
			}
			fmt.Fprintln(a.stdout, "tgmcp stopped.")
			return nil
		},
	}
}

func (a *app) logsCommand() *cobra.Command {
	var (
		follow bool
		lines  int
	)
	cmd := &cobra.Command{
		Use:   "logs",
		Short: "Show the log of the background daemon",
		Long: `Show the log of the daemon that was started in the background (by "tgmcp",
"tgmcp open" or "tgmcp stdio"). A daemon run with "tgmcp serve" logs to its own
stderr instead.`,
		Args: args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			if lines < 0 {
				return usagef("--lines must not be negative")
			}
			paths, err := a.paths()
			if err != nil {
				return err
			}
			return a.runLogs(cmd.Context(), paths.LogFile(), lines, follow)
		},
	}
	cmd.Flags().BoolVarP(&follow, "follow", "f", false, "keep printing new lines until interrupted")
	cmd.Flags().IntVarP(&lines, "lines", "n", 100, "number of lines to show from the end (0 for the whole file)")
	return cmd
}

const (
	// logPoll is how often `tgmcp logs -f` looks for new lines.
	logPoll = 250 * time.Millisecond
	// logTailWindow is how far back from the end `tgmcp logs` looks for the
	// last lines.
	logTailWindow = 1 << 20
)

func (a *app) runLogs(ctx context.Context, path string, lines int, follow bool) error {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		fmt.Fprintf(a.stderr, "No log yet at %s: only a daemon started in the background writes it.\n", path)
		if !follow {
			return nil
		}
		if f, err = waitForFile(ctx, path); err != nil {
			return nil // interrupted
		}
	} else if err != nil {
		return err
	}
	defer func() { f.Close() }()

	offset, err := tailOffset(f, lines)
	if err != nil {
		return err
	}
	for {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return err
		}
		n, err := io.Copy(a.stdout, f)
		if err != nil {
			return err
		}
		offset += n
		if !follow {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(logPoll):
		}
		// The file is replaced when it is rotated: start over on the new one.
		if st, err := os.Stat(path); err == nil {
			if cur, cerr := f.Stat(); cerr != nil || !os.SameFile(st, cur) || st.Size() < offset {
				next, oerr := os.Open(path)
				if oerr != nil {
					continue
				}
				f.Close()
				f, offset = next, 0
			}
		}
	}
}

// waitForFile waits until the file exists and opens it.
func waitForFile(ctx context.Context, path string) (*os.File, error) {
	for {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(logPoll):
		}
		if f, err := os.Open(path); err == nil {
			return f, nil
		}
	}
}

// tailOffset returns the offset at which the last n lines of the file start;
// 0 lines means the whole file.
func tailOffset(f *os.File, n int) (int64, error) {
	if n == 0 {
		return 0, nil
	}
	st, err := f.Stat()
	if err != nil {
		return 0, err
	}
	start := max(st.Size()-logTailWindow, 0)
	buf := make([]byte, st.Size()-start)
	if _, err := f.ReadAt(buf, start); err != nil && !errors.Is(err, io.EOF) {
		return 0, err
	}
	// Walk back over n line ends, not counting the one that ends the file.
	end := len(buf)
	if end > 0 && buf[end-1] == '\n' {
		end--
	}
	for i := end - 1; i >= 0; i-- {
		if buf[i] == '\n' {
			if n--; n == 0 {
				return start + int64(i) + 1, nil
			}
		}
	}
	return start, nil
}

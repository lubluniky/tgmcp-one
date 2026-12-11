// Package cli implements the tgmcp command line.
//
// Apart from `tgmcp serve`, which is the daemon, every command is a client of
// the running daemon: it finds it through the runtime file of the data
// directory, starts it in the background if needed, and talks to its control
// API. The CLI never opens the state file itself.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/daemon"
)

// Version is the tgmcp version, set at build time with
// -ldflags "-X github.com/lubluniky/tgmcp-one/internal/cli.Version=...".
var Version = "dev"

// Exit codes of the command line.
const (
	exitOK = 0
	// exitError: the command failed.
	exitError = 1
	// exitUsage: the command line was wrong.
	exitUsage = 2
	// exitNotRunning: `tgmcp status` found no daemon.
	exitNotRunning = 3
	// exitAlreadyRunning: `tgmcp serve` found another daemon on the data
	// directory.
	exitAlreadyRunning = daemon.ExitCodeAlreadyRunning
)

// Execute runs the command line and returns the process exit code.
func Execute(ctx context.Context, args []string) int {
	return newApp(os.Stdin, os.Stdout, os.Stderr).execute(ctx, args)
}

// app is one invocation of the command line.
type app struct {
	stdin  io.Reader
	stdout io.Writer
	stderr io.Writer

	// dataDir is the --data-dir flag.
	dataDir string

	// The outside world, replaced in tests.
	ensureRunning func(ctx context.Context, paths config.Paths) (*daemon.Runtime, error)
	// openFile opens a local file in the browser: the launcher page of a
	// login link, never the link itself.
	openFile    func(path string) error
	executable  func() (string, error)
	interactive func() bool
}

func newApp(stdin io.Reader, stdout, stderr io.Writer) *app {
	return &app{
		stdin:         stdin,
		stdout:        stdout,
		stderr:        stderr,
		ensureRunning: daemon.EnsureRunning,
		openFile:      daemon.OpenFile,
		executable:    os.Executable,
		interactive:   func() bool { return isTerminal(stdin) && isTerminal(stdout) },
	}
}

// usageError is a mistake in the command line: exit code 2 and a pointer to
// the help.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usagef(format string, args ...any) error {
	return usageError{fmt.Errorf(format, args...)}
}

// codedError carries a specific exit code. A nil err means that the command
// already said what there is to say.
type codedError struct {
	code int
	err  error
}

func (e codedError) Error() string {
	if e.err == nil {
		return fmt.Sprintf("exit status %d", e.code)
	}
	return e.err.Error()
}

func (e codedError) Unwrap() error { return e.err }

func (a *app) execute(ctx context.Context, args []string) int {
	root := a.rootCommand()
	root.SetArgs(args)
	cmd, err := root.ExecuteContextC(ctx)
	if err == nil {
		return exitOK
	}

	var usage usageError
	var coded codedError
	switch {
	case errors.As(err, &usage):
		fmt.Fprintf(a.stderr, "tgmcp: %v\nRun '%s --help' for usage.\n", err, cmd.CommandPath())
		return exitUsage
	case errors.As(err, &coded):
		if coded.err != nil {
			fmt.Fprintf(a.stderr, "tgmcp: %v\n", coded.err)
		}
		return coded.code
	case errors.Is(err, context.Canceled) && ctx.Err() != nil:
		// Interrupted by the user: nothing to explain.
		return exitError
	default:
		fmt.Fprintf(a.stderr, "tgmcp: %v\n", err)
		return exitError
	}
}

func (a *app) rootCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "tgmcp",
		Short: "Self-hosted Telegram MCP server",
		Long: `tgmcp gives MCP clients (Claude Code, Claude Desktop, Cursor, ...) access to
your personal Telegram accounts.

Run "tgmcp" to open the admin UI in your browser: sign in to Telegram there,
then connect a client (see "tgmcp config").`,
		Version: Version,
		// Errors and usage are printed by execute, to stderr: `tgmcp stdio`
		// must never write anything but JSON-RPC to stdout.
		SilenceErrors: true,
		SilenceUsage:  true,
		Args:          unknownCommand,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// `tgmcp` alone is `tgmcp open`.
			return a.runOpen(cmd.Context(), false)
		},
	}
	root.SetIn(a.stdin)
	root.SetOut(a.stdout)
	root.SetErr(a.stderr)
	root.SetVersionTemplate("tgmcp {{.Version}}\n")
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error { return usageError{err} })
	root.CompletionOptions.HiddenDefaultCmd = true
	// How close a mistyped command must be to a real one to be suggested.
	root.SuggestionsMinimumDistance = 2
	root.PersistentFlags().StringVar(&a.dataDir, "data-dir", "",
		"data directory (default $"+config.EnvHome+" or ~/"+config.DirName+")")

	root.AddCommand(
		a.openCommand(),
		a.serveCommand(),
		a.stdioCommand(),
		a.statusCommand(),
		a.stopCommand(),
		a.logsCommand(),
		a.tokenCommand(),
		a.configCommand(),
		a.versionCommand(),
	)
	return root
}

// unknownCommand rejects arguments of a command that only has subcommands,
// naming the closest ones.
func unknownCommand(cmd *cobra.Command, args []string) error {
	if len(args) == 0 {
		return nil
	}
	msg := fmt.Sprintf("unknown command %q for %q", args[0], cmd.CommandPath())
	if suggestions := cmd.SuggestionsFor(args[0]); len(suggestions) > 0 {
		msg += fmt.Sprintf(" (did you mean %q?)", strings.Join(suggestions, `", "`))
	}
	return usageError{errors.New(msg)}
}

// args wraps an argument validator of cobra so that its failures are usage
// errors.
func args(validate cobra.PositionalArgs) cobra.PositionalArgs {
	return func(cmd *cobra.Command, a []string) error {
		if err := validate(cmd, a); err != nil {
			return usageError{err}
		}
		return nil
	}
}

func (a *app) versionCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  args(cobra.NoArgs),
		RunE: func(*cobra.Command, []string) error {
			fmt.Fprintf(a.stdout, "tgmcp %s\n", Version)
			return nil
		},
	}
}

// paths resolves the data directory, creating it if needed.
func (a *app) paths() (config.Paths, error) {
	return config.Resolve(a.dataDir)
}

// daemon returns the running daemon, starting it in the background if none
// runs.
func (a *app) daemon(ctx context.Context) (config.Paths, *daemon.Runtime, error) {
	paths, err := a.paths()
	if err != nil {
		return paths, nil, err
	}
	rt, err := a.ensureRunning(ctx, paths)
	if err != nil {
		return paths, nil, err
	}
	return paths, rt, nil
}

// isTerminal reports whether a stream is a terminal, as opposed to a pipe, a
// file or a stream of a test.
func isTerminal(stream any) bool {
	f, ok := stream.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

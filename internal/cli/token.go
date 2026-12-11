package cli

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"

	"github.com/lubluniky/tgmcp-one/internal/core"
)

func (a *app) tokenCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "token",
		Short: "Manage access tokens of remote MCP clients",
		Long: `Manage the access tokens that MCP clients present to the HTTP endpoint (/mcp).

Clients started through "tgmcp stdio" on this machine need no token. A token
has an access level:

  read   only tools that do not change anything
  write  also sending, editing own messages, marking as read, reacting, ...
  full   also destructive tools: deleting, leaving chats, blocking, ...

and may be limited to some of the accounts.`,
		Args: unknownCommand,
		RunE: func(cmd *cobra.Command, _ []string) error { return cmd.Help() },
	}
	cmd.AddCommand(a.tokenCreateCommand(), a.tokenListCommand(), a.tokenRevokeCommand())
	return cmd
}

func (a *app) tokenCreateCommand() *cobra.Command {
	var (
		name     string
		access   string
		accounts []string
		asJSON   bool
	)
	cmd := &cobra.Command{
		Use:   "create --name NAME [--access read|write|full] [--account ID ...]",
		Short: "Create an access token and print its secret once",
		Args:  args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			name = strings.TrimSpace(name)
			if name == "" {
				return usagef("--name is required: a label to recognize the token by, e.g. the client that uses it")
			}
			level := core.Access(strings.ToLower(strings.TrimSpace(access)))
			if !level.Valid() {
				return usagef("--access must be read, write or full, not %q", access)
			}
			return a.runTokenCreate(cmd.Context(), core.TokenCreateRequest{Name: name, Access: level, Accounts: accounts}, asJSON)
		},
	}
	cmd.Flags().StringVar(&name, "name", "", "label of the token (required)")
	cmd.Flags().StringVar(&access, "access", string(core.AccessRead), "access level: read, write or full")
	cmd.Flags().StringArrayVar(&accounts, "account", nil, "limit the token to this account ID (repeatable; default: all accounts)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// tokenCreateOutput is the JSON form of `tgmcp token create`.
type tokenCreateOutput struct {
	core.TokenCreateResponse
	// MCPURL is the endpoint the token is for.
	MCPURL string `json:"mcp_url"`
}

func (a *app) runTokenCreate(ctx context.Context, req core.TokenCreateRequest, asJSON bool) error {
	_, rt, err := a.daemon(ctx)
	if err != nil {
		return err
	}
	client := rt.Client()
	created, err := client.CreateToken(ctx, req)
	if err != nil {
		return fmt.Errorf("create the token: %w", err)
	}
	// The token exists from here on: whatever fails below, its secret must
	// still be printed, as it cannot be shown again.
	endpoint := mcpEndpoint(rt)
	if status, err := client.Status(ctx); err == nil {
		endpoint = remoteEndpoint(status, endpoint)
	}
	if asJSON {
		return writeJSON(a.stdout, tokenCreateOutput{TokenCreateResponse: *created, MCPURL: endpoint})
	}

	token := created.Token
	fmt.Fprintf(a.stdout, "Created token %q (id %s, access %s, accounts: %s).\n\n", token.Name, token.ID, token.Access, accountScope(token.Accounts))
	fmt.Fprintf(a.stdout, "Secret, shown only this once:\n  %s\n\n", created.Secret)
	fmt.Fprintf(a.stdout, "To connect an MCP client over HTTP:\n  URL:     %s\n  Header:  Authorization: Bearer %s\n", endpoint, created.Secret)
	if isLoopbackURL(endpoint) {
		fmt.Fprintln(a.stdout, "\nThis URL works on this machine only. For clients elsewhere, publish tgmcp behind a")
		fmt.Fprintln(a.stdout, "reverse proxy with TLS and use https://<your-host>/mcp (see the README).")
	}
	return nil
}

// remoteEndpoint returns the MCP URL to give to an MCP client that connects
// over HTTP: the public one if the daemon is published behind a reverse proxy,
// else the local one, else fallback.
func remoteEndpoint(status *core.StatusResponse, fallback string) string {
	switch {
	case status.PublicMCPURL != "":
		return status.PublicMCPURL
	case status.MCPURL != "":
		return status.MCPURL
	}
	return fallback
}

func accountScope(accounts []string) string {
	if len(accounts) == 0 {
		return "all"
	}
	return strings.Join(accounts, ", ")
}

// isLoopbackURL reports whether the URL points at this machine.
func isLoopbackURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	host := u.Hostname()
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (a *app) tokenListCommand() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:     "list",
		Aliases: []string{"ls"},
		Short:   "List the access tokens",
		Args:    args(cobra.NoArgs),
		RunE: func(cmd *cobra.Command, _ []string) error {
			ctx := cmd.Context()
			_, rt, err := a.daemon(ctx)
			if err != nil {
				return err
			}
			tokens, err := rt.Client().Tokens(ctx)
			if err != nil {
				return fmt.Errorf("list the tokens: %w", err)
			}
			if asJSON {
				if tokens == nil {
					tokens = []core.TokenInfo{}
				}
				return writeJSON(a.stdout, core.TokenListResponse{Tokens: tokens})
			}
			if len(tokens) == 0 {
				fmt.Fprintln(a.stdout, "No access tokens. Create one with `tgmcp token create --name NAME --access read`.")
				return nil
			}
			table := tabwriter.NewWriter(a.stdout, 0, 4, 2, ' ', 0)
			fmt.Fprintln(table, "ID\tNAME\tACCESS\tACCOUNTS\tSECRET\tCREATED\tLAST USED")
			for _, t := range tokens {
				fmt.Fprintf(table, "%s\t%s\t%s\t%s\t%s…\t%s\t%s\n",
					t.ID, t.Name, t.Access, accountScope(t.Accounts), t.Prefix, day(t.CreatedAt), day(t.LastUsedAt))
			}
			return table.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

// day formats a date for a table; a zero time is "never".
func day(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return t.Local().Format("2006-01-02 15:04")
}

func (a *app) tokenRevokeCommand() *cobra.Command {
	return &cobra.Command{
		Use:     "revoke ID",
		Aliases: []string{"rm", "delete"},
		Short:   "Revoke an access token",
		Args:    args(cobra.ExactArgs(1)),
		RunE: func(cmd *cobra.Command, argv []string) error {
			ctx := cmd.Context()
			_, rt, err := a.daemon(ctx)
			if err != nil {
				return err
			}
			if err := rt.Client().RevokeToken(ctx, argv[0]); err != nil {
				return fmt.Errorf("revoke token %s: %w (see `tgmcp token list`)", argv[0], err)
			}
			fmt.Fprintf(a.stdout, "Token %s revoked.\n", argv[0])
			return nil
		},
	}
}

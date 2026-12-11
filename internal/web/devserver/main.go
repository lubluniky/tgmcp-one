// Command devserver runs the admin web application against the in-memory fake
// Telegram layer (internal/core/coretest) and a throw-away store, for working
// on the UI without a Telegram account and without touching ~/.tgmcp.
//
//	go run ./internal/web/devserver -addr 127.0.0.1:8585 -seed
//
// It prints a one-time login link. The fake login accepts any phone number
// and the code 12345; with -password it also asks for that two-step
// verification password. A QR login completes by itself after -scan-after.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"sync"
	"syscall"
	"time"

	"github.com/lubluniky/tgmcp-one/internal/audit"
	"github.com/lubluniky/tgmcp-one/internal/core"
	"github.com/lubluniky/tgmcp-one/internal/core/coretest"
	"github.com/lubluniky/tgmcp-one/internal/store"
	"github.com/lubluniky/tgmcp-one/internal/web"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "devserver:", err)
		os.Exit(1)
	}
}

func run() error {
	addr := flag.String("addr", "127.0.0.1:8585", "listen address")
	seed := flag.Bool("seed", false, "start with sample accounts, tokens and activity")
	noCredentials := flag.Bool("no-credentials", false, "start without Telegram API credentials (first-run experience)")
	password := flag.String("password", "", "two-step verification password the fake login asks for")
	adminPassword := flag.String("admin-password", "", "set this admin password for the UI")
	publicURL := flag.String("public-url", "", "set this public URL")
	scanAfter := flag.Duration("scan-after", 4*time.Second, "complete a QR login after this delay (0: never)")
	flag.Parse()

	dir, err := os.MkdirTemp("", "tgmcp-devserver-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)

	st, err := store.Open(filepath.Join(dir, "state.json"))
	if err != nil {
		return err
	}
	auditLog, err := audit.New("")
	if err != nil {
		return err
	}
	logger := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))

	mgr := coretest.NewManager()
	mgr.Password = *password
	mgr.NoCredentials = *noCredentials
	if !*noCredentials {
		if _, err := st.UpdateSettings(func(s *store.Settings) error {
			s.APIID, s.APIHash = 12345, "0123456789abcdef0123456789abcdef"
			return nil
		}); err != nil {
			return err
		}
	}
	if *adminPassword != "" {
		if err := st.SetAdminPassword(*adminPassword); err != nil {
			return err
		}
	}
	if *publicURL != "" {
		if _, err := st.UpdateSettings(func(s *store.Settings) error { s.PublicURL = *publicURL; return nil }); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// The fake keeps accounts in memory, while the store validates token
	// scopes against its own records: mirror them. Also plays the phone that
	// scans the QR code.
	events, unsubscribe := mgr.Subscribe()
	defer unsubscribe()
	go follow(ctx, mgr, st, events, *scanAfter, logger)

	if *seed {
		seedData(mgr, st, auditLog)
	}

	listener, err := net.Listen("tcp", *addr)
	if err != nil {
		return err
	}
	baseURL := "http://" + listener.Addr().String()
	adminSecret, err := store.NewSecret(32)
	if err != nil {
		return err
	}
	handler, err := web.New(web.Deps{
		Manager:     mgr,
		Store:       st,
		Audit:       auditLog,
		Logger:      logger,
		AdminSecret: adminSecret,
		Version:     "dev",
		StartedAt:   time.Now().UTC(),
		ListenURL:   baseURL,
		Shutdown:    stop,
	})
	if err != nil {
		return err
	}
	// No WriteTimeout: the event stream of the UI is long-lived.
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
		BaseContext:       func(net.Listener) context.Context { return ctx },
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- srv.Serve(listener) }()

	link, err := loginLink(baseURL, adminSecret)
	if err != nil {
		return err
	}
	fmt.Printf("tgmcp devserver (fake Telegram, data in %s)\n", dir)
	fmt.Printf("  open:         %s\n", link)
	fmt.Printf("  admin secret: %s\n", adminSecret)
	fmt.Printf("  login code:   %s\n", mgr.Code)

	select {
	case err := <-serveErr:
		return err
	case <-ctx.Done():
	}
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := srv.Shutdown(shutdownCtx); err != nil && !errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return nil
}

// loginLink asks the control API for a one-time login link, like the CLI.
func loginLink(baseURL, adminSecret string) (string, error) {
	req, err := http.NewRequest(http.MethodPost, baseURL+"/internal/v1/login-link", bytes.NewReader(nil))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+adminSecret)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("login link: unexpected status %s", resp.Status)
	}
	var link core.LoginLinkResponse
	if err := json.NewDecoder(resp.Body).Decode(&link); err != nil {
		return "", err
	}
	return link.URL, nil
}

// follow reacts to the notifications of the fake manager: it mirrors the
// accounts into the store and completes QR logins after a delay.
func follow(ctx context.Context, mgr *coretest.Manager, st *store.Store, events <-chan core.Notification, scanAfter time.Duration, logger *slog.Logger) {
	var mu sync.Mutex
	scanning := map[string]bool{}
	for {
		select {
		case <-ctx.Done():
			return
		case n, ok := <-events:
			if !ok {
				return
			}
			syncAccounts(mgr, st, logger)
			if n.Kind != core.NotifyLogin || scanAfter <= 0 {
				continue
			}
			status, err := mgr.LoginStatus(n.AccountID)
			if err != nil || status.Step != core.LoginStepQR {
				continue
			}
			mu.Lock()
			already := scanning[n.AccountID]
			scanning[n.AccountID] = true
			mu.Unlock()
			if already {
				continue
			}
			time.AfterFunc(scanAfter, func() {
				mu.Lock()
				delete(scanning, n.AccountID)
				mu.Unlock()
				if err := mgr.ScanQR(n.AccountID); err != nil {
					logger.Debug("fake QR scan skipped", "account", n.AccountID, "err", err)
				}
			})
		}
	}
}

// syncAccounts makes the account records of the store match the manager.
func syncAccounts(mgr *coretest.Manager, st *store.Store, logger *slog.Logger) {
	current := map[string]bool{}
	for _, info := range mgr.Accounts() {
		current[info.ID] = true
		err := st.PutAccount(store.AccountRecord{
			ID: info.ID, Label: info.Label, ReadOnly: info.ReadOnly, UserID: info.UserID,
			FirstName: info.FirstName, LastName: info.LastName, Username: info.Username,
			Phone: info.Phone, Premium: info.Premium, CreatedAt: info.CreatedAt,
		})
		if err != nil {
			logger.Error("mirror account into the store", "account", info.ID, "err", err)
		}
	}
	for _, rec := range st.Accounts() {
		if !current[rec.ID] {
			if err := st.DeleteAccount(rec.ID); err != nil {
				logger.Error("remove account from the store", "account", rec.ID, "err", err)
			}
		}
	}
}

// seedData fills the fake with sample accounts, tokens and tool calls.
func seedData(mgr *coretest.Manager, st *store.Store, auditLog *audit.Log) {
	now := time.Now().UTC()
	ada := mgr.AddAccount(core.AccountInfo{
		Label: "work", UserID: 100200300, FirstName: "Ada", LastName: "Lovelace",
		Username: "ada", Phone: "15550101234", Premium: true, CreatedAt: now.Add(-72 * time.Hour),
	}, nil)
	grace := mgr.AddAccount(core.AccountInfo{
		UserID: 100200301, FirstName: "Grace", LastName: "Hopper", Username: "amazing_grace",
		Phone: "447700900123", ReadOnly: true, State: core.StateAuthRequired, CreatedAt: now.Add(-24 * time.Hour),
	}, nil)
	syncAccounts(mgr, st, slog.Default())

	if _, _, err := st.CreateToken("Cursor on the laptop", core.AccessWrite, []string{ada.ID()}); err != nil {
		slog.Default().Error("seed token", "err", err)
	}
	if _, _, err := st.CreateToken("Home server", core.AccessRead, nil); err != nil {
		slog.Default().Error("seed token", "err", err)
	}

	calls := []audit.Entry{
		{Tool: "list_chats", Class: "read", Token: "stdio", Account: ada.ID(), OK: true, DurationMS: 184},
		{Tool: "get_messages", Class: "read", Token: "stdio", Account: ada.ID(), Target: "-1001234567890", OK: true, DurationMS: 412},
		{Tool: "send_message", Class: "write", Token: "Cursor on the laptop", Account: ada.ID(), Target: "@durov", OK: true, DurationMS: 655},
		{Tool: "send_message", Class: "write", Token: "Home server", Account: grace.ID(), Target: "me", OK: false,
			Error: "This token has read access only: sending messages needs write access.", DurationMS: 2},
		{Tool: "search_messages", Class: "read", Token: "Home server", Account: ada.ID(), Target: "-1009876543210", OK: true, DurationMS: 1320},
		{Tool: "delete_messages", Class: "destructive", Token: "stdio", Account: ada.ID(), Target: "777000", OK: true, DurationMS: 240},
	}
	for i, call := range calls {
		call.Time = now.Add(-time.Duration(len(calls)-i) * 7 * time.Minute)
		auditLog.Record(call)
	}
}

package web

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strconv"
	"strings"

	"github.com/lubluniky/tgmcp-one/internal/config"
	"github.com/lubluniky/tgmcp-one/internal/store"
)

// settingsResponse is the body of GET and PATCH /api/v1/settings. It never
// contains api_hash or the proxy password.
type settingsResponse struct {
	// APIID is the stored api_id (0 if not set). APIHashSet reports whether
	// an api_hash is stored: the value itself is write-only.
	APIID      int  `json:"api_id"`
	APIHashSet bool `json:"api_hash_set"`
	// CredentialsSet reports whether effective credentials exist;
	// CredentialsFromEnv that the environment provides them, so that the
	// stored ones are not used.
	CredentialsSet     bool `json:"credentials_set"`
	CredentialsFromEnv bool `json:"credentials_from_env"`

	// Proxy is the stored proxy URL without its password.
	Proxy            string `json:"proxy"`
	ProxyPasswordSet bool   `json:"proxy_password_set"`

	// Listen is the stored listen address ("" means the default),
	// ListenEffective the address the next start will use, ListenFromEnv
	// reports that the environment overrides the stored one.
	Listen          string `json:"listen"`
	ListenEffective string `json:"listen_effective"`
	ListenFromEnv   bool   `json:"listen_from_env"`

	// PublicURL is the stored external base URL, PublicURLEffective the one
	// in use, PublicURLFromEnv reports an override by the environment.
	PublicURL          string `json:"public_url"`
	PublicURLEffective string `json:"public_url_effective"`
	PublicURLFromEnv   bool   `json:"public_url_from_env"`

	AdminPasswordSet bool `json:"admin_password_set"`

	// RestartRequired is set by an update that takes effect only after the
	// daemon restarts (the listen address).
	RestartRequired bool `json:"restart_required,omitempty"`
	// Warning is set by an update that was saved but could not be applied.
	Warning string `json:"warning,omitempty"`
}

func envSet(name string) bool { return strings.TrimSpace(os.Getenv(name)) != "" }

func (s *server) settingsView() settingsResponse {
	set := s.deps.Store.Settings()
	_, _, credentialsSet, fromEnv := s.deps.Store.Credentials()
	proxy, proxyPassword := redactProxy(set.Proxy)
	return settingsResponse{
		APIID:              set.APIID,
		APIHashSet:         set.APIHash != "",
		CredentialsSet:     credentialsSet,
		CredentialsFromEnv: fromEnv,
		Proxy:              proxy,
		ProxyPasswordSet:   proxyPassword,
		Listen:             set.Listen,
		ListenEffective:    s.deps.Store.ListenAddr(),
		ListenFromEnv:      envSet(config.EnvListen),
		PublicURL:          set.PublicURL,
		PublicURLEffective: s.deps.Store.PublicURL(),
		PublicURLFromEnv:   envSet(config.EnvPublicURL),
		AdminPasswordSet:   s.deps.Store.HasAdminPassword(),
	}
}

// redactProxy removes the password from a proxy URL. A value that does not
// parse (a state file edited by hand) is not shown at all: it cannot be told
// apart from one that holds a password.
func redactProxy(raw string) (redacted string, hadPassword bool) {
	u, err := url.Parse(raw)
	if err != nil {
		return "", false
	}
	if u.User == nil {
		return raw, false
	}
	if _, ok := u.User.Password(); !ok {
		return raw, false
	}
	u.User = url.User(u.User.Username())
	return u.String(), true
}

func (s *server) handleSettings(w http.ResponseWriter, _ *http.Request) {
	writeJSON(w, http.StatusOK, s.settingsView())
}

// settingsPatch is the body of PATCH /api/v1/settings. Absent fields are
// kept, so that the write-only values (api_hash, the proxy password) are not
// lost when something else is changed. An empty string or zero clears a
// field.
type settingsPatch struct {
	APIID     *int    `json:"api_id"`
	APIHash   *string `json:"api_hash"`
	Proxy     *string `json:"proxy"`
	Listen    *string `json:"listen"`
	PublicURL *string `json:"public_url"`
}

var apiHashRe = regexp.MustCompile(`^[0-9a-f]{32}$`)

// apply validates the patch and applies it to the settings.
func (p settingsPatch) apply(set *store.Settings) error {
	if p.APIID != nil {
		if *p.APIID < 0 {
			return badRequest("invalid_api_id", "api_id must be a positive number.")
		}
		set.APIID = *p.APIID
	}
	if p.APIHash != nil {
		hash := strings.ToLower(strings.TrimSpace(*p.APIHash))
		if hash != "" && !apiHashRe.MatchString(hash) {
			return badRequest("invalid_api_hash", "api_hash must be the 32 hexadecimal characters shown on my.telegram.org.")
		}
		set.APIHash = hash
	}
	if (p.APIID != nil || p.APIHash != nil) && (set.APIID > 0) != (set.APIHash != "") {
		return badRequest("invalid_credentials", "api_id and api_hash must be set together.")
	}
	if p.Proxy != nil {
		proxy := strings.TrimSpace(*p.Proxy)
		if err := validateProxy(proxy); err != nil {
			return err
		}
		set.Proxy = proxy
	}
	if p.Listen != nil {
		listen := strings.TrimSpace(*p.Listen)
		if err := validateListen(listen); err != nil {
			return err
		}
		set.Listen = listen
	}
	if p.PublicURL != nil {
		public := strings.TrimRight(strings.TrimSpace(*p.PublicURL), "/")
		if err := validatePublicURL(public); err != nil {
			return err
		}
		set.PublicURL = public
	}
	return nil
}

// validPort reports whether s is a TCP port number.
func validPort(s string) bool {
	n, err := strconv.Atoi(s)
	return err == nil && n >= 1 && n <= 65535
}

// validateProxy accepts "" or socks5://[user:pass@]host:port.
func validateProxy(raw string) error {
	if raw == "" {
		return nil
	}
	invalid := badRequest("invalid_proxy", "The proxy must look like socks5://host:port or socks5://user:password@host:port.")
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "socks5" || u.Hostname() == "" || !validPort(u.Port()) {
		return invalid
	}
	if (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return invalid
	}
	return nil
}

// validateListen accepts "" or host:port; the host may be empty (all
// interfaces).
func validateListen(raw string) error {
	if raw == "" {
		return nil
	}
	host, port, err := net.SplitHostPort(raw)
	if err != nil || !validPort(port) || strings.ContainsAny(host, " /@") {
		return badRequest("invalid_listen", "The listen address must look like 127.0.0.1:8484.")
	}
	return nil
}

// validatePublicURL accepts "" or an http(s) origin without a path: every
// route of the daemon is served from the root.
func validatePublicURL(raw string) error {
	if raw == "" {
		return nil
	}
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		(u.Port() != "" && !validPort(u.Port())) {
		return badRequest("invalid_public_url", "The public URL must look like https://tg.example.com, without a path.")
	}
	return nil
}

// handleSettingsUpdate saves the settings. A change of the Telegram
// credentials or the proxy restarts the Telegram clients right away; a change
// of the listen address needs a restart of the daemon.
func (s *server) handleSettingsUpdate(w http.ResponseWriter, r *http.Request) {
	var patch settingsPatch
	if err := decodeJSON(w, r, &patch); err != nil {
		s.fail(w, r, err)
		return
	}
	before := s.deps.Store.Settings()
	listenBefore := s.deps.Store.ListenAddr()
	after, err := s.deps.Store.UpdateSettings(patch.apply)
	if err != nil {
		s.fail(w, r, err)
		return
	}
	s.log.Info("settings updated")

	var warning string
	if after.APIID != before.APIID || after.APIHash != before.APIHash || after.Proxy != before.Proxy {
		ctx, cancel := operationContext(r)
		defer cancel()
		if err := s.deps.Manager.Reload(ctx); err != nil {
			s.log.Error("reload Telegram clients after a settings change", "err", err)
			warning = "The settings were saved, but restarting the Telegram clients failed. Restart tgmcp."
		}
	}
	view := s.settingsView()
	view.RestartRequired = s.deps.Store.ListenAddr() != listenBefore
	view.Warning = warning
	writeJSON(w, http.StatusOK, view)
}

type passwordSetRequest struct {
	Password string `json:"password"`
	// CurrentPassword is the admin password in force. It is required when one
	// is set.
	CurrentPassword string `json:"current_password"`
}

// confirmCurrentPassword checks the admin password in force before it is
// replaced or removed, if one is set: a session, however it was obtained,
// must not be able to swap the password silently and so outlive a sign-out.
// It answers the request itself and returns false on failure. The checks
// share the rate limit of password logins.
func (s *server) confirmCurrentPassword(w http.ResponseWriter, r *http.Request, current string) bool {
	if !s.deps.Store.HasAdminPassword() {
		return true
	}
	if !s.allowPasswordAttempt(w, r) {
		return false
	}
	if !s.deps.Store.CheckAdminPassword(current) {
		s.log.Warn("admin password change refused: wrong current password")
		// Not 401: the session is fine, and the UI takes 401 as its end.
		writeError(w, http.StatusForbidden, "invalid_current_password", "The current admin password is wrong.")
		return false
	}
	return true
}

// handlePasswordSet sets the admin password, which allows signing in without
// the CLI. Changing an existing password needs that password. Other browsers
// are signed out.
func (s *server) handlePasswordSet(w http.ResponseWriter, r *http.Request) {
	var req passwordSetRequest
	if err := decodeJSON(w, r, &req); err != nil {
		s.fail(w, r, err)
		return
	}
	if len(req.Password) < 8 {
		s.fail(w, r, badRequest("weak_password", "The password must be at least 8 characters."))
		return
	}
	if !s.confirmCurrentPassword(w, r, req.CurrentPassword) {
		return
	}
	if err := s.deps.Store.SetAdminPassword(req.Password); err != nil {
		s.fail(w, r, err)
		return
	}
	s.sessions.removeOthers(s.sessionID(r))
	s.log.Info("admin password set")
	noContent(w)
}

type passwordRemoveRequest struct {
	// CurrentPassword is the admin password to remove.
	CurrentPassword string `json:"current_password"`
}

// handlePasswordRemove removes the admin password: the UI is then reachable
// only through "tgmcp open". It needs the password that is removed. Other
// browsers are signed out.
func (s *server) handlePasswordRemove(w http.ResponseWriter, r *http.Request) {
	var req passwordRemoveRequest
	if r.ContentLength != 0 {
		if err := decodeJSON(w, r, &req); err != nil {
			s.fail(w, r, err)
			return
		}
	}
	if !s.confirmCurrentPassword(w, r, req.CurrentPassword) {
		return
	}
	if err := s.deps.Store.SetAdminPassword(""); err != nil {
		s.fail(w, r, err)
		return
	}
	s.sessions.removeOthers(s.sessionID(r))
	s.log.Info("admin password removed")
	noContent(w)
}

// Package commands provides opt-in, owner-only Telegram commands for local MCP agents.
package commands

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strconv"
	"strings"
	"time"
	"unicode"
)

type Config struct {
	Key       string             `json:"key"`
	Port      int                `json:"port"`
	Owners    map[string]int64   `json:"owners"`
	Commands  map[string]Rule    `json:"commands"`
	Profiles  map[string]Profile `json:"profiles"`
	Routes    map[string]bool    `json:"routes"`
	MaxAgents int                `json:"max_agents"`
}
type Rule struct {
	NeedsInput  bool   `json:"needs_input"`
	Help        string `json:"help"`
	Action      string `json:"action"`
	Instruction string `json:"instruction"`
	Profile     string `json:"profile"`
}
type Profile struct {
	Route  string `json:"route,omitempty"`
	Model  string `json:"model,omitempty"`
	Effort string `json:"effort,omitempty"`
	Tier   string `json:"tier,omitempty"`
}

var name = regexp.MustCompile(`^[\pL\pN_-]{1,48}$`)
var invalid = errors.New("invalid commands.json: check owners, commands, profiles and loopback routes against the example")

func load(dir string) (*Config, error) {
	f, err := os.Open(filepath.Join(dir, "commands.json"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer f.Close()
	raw, err := io.ReadAll(io.LimitReader(f, 65537))
	if err != nil || len(raw) > 65536 {
		return nil, invalid
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if dec.Decode(&cfg) != nil || dec.Decode(new(any)) != io.EOF {
		return nil, invalid
	}
	if cfg.MaxAgents == 0 {
		cfg.MaxAgents = 4
	}
	if cfg.MaxAgents < 1 || cfg.MaxAgents > 32 || len(cfg.Owners) == 0 || len(cfg.Commands) == 0 || len(cfg.help()) > 3500 {
		return nil, invalid
	}
	for id, user := range cfg.Owners {
		if id == "" || user <= 0 {
			return nil, invalid
		}
	}
	for k, r := range cfg.Commands {
		if len(k) < 2 || !strings.ContainsRune(".!@", rune(k[0])) || !name.MatchString(k[1:]) || strings.TrimSpace(r.Help) == "" {
			return nil, invalid
		}
		switch r.Action {
		case "help", "cancel":
		case "", "task":
		default:
			return nil, invalid
		}
		if _, ok := cfg.Profiles[r.Profile]; r.Profile != "" && !ok {
			return nil, invalid
		}
	}
	for k, p := range cfg.Profiles {
		if !name.MatchString(k) || !cfg.hasRoute(p.Route) {
			return nil, invalid
		}
	}
	for route, enabled := range cfg.Routes {
		if !regexp.MustCompile(`^[a-zA-Z0-9_-]{1,48}$`).MatchString(route) {
			return nil, invalid
		}
		if enabled && (cfg.Port < 1024 || cfg.Port > 65535 || !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(cfg.Key)) {
			return nil, invalid
		}
	}
	if cfg.Key != "" && runtime.GOOS != "windows" {
		info, err := f.Stat()
		if err != nil || info.Mode().Perm()&0077 != 0 {
			return nil, errors.New("commands.json contains a key and requires owner-only permissions (0600)")
		}
	}
	return &cfg, nil
}

func (c *Config) hasRoute(k string) bool {
	_, ok := c.Routes[k]
	return ok || k == "" || k == "default"
}

func split(s string) (string, string) {
	i := strings.IndexFunc(s, unicode.IsSpace)
	if i < 0 {
		return s, ""
	}
	return s[:i], strings.TrimLeftFunc(s[i:], unicode.IsSpace)
}

type Request struct {
	Command     string  `json:"command"`
	Text        string  `json:"text"`
	Instruction string  `json:"instruction,omitempty"`
	Profile     Profile `json:"profile"`
	Agents      int     `json:"agents,omitempty"`
	WatchUntil  string  `json:"watch_until,omitempty"`
}

func (c *Config) parse(key, body string, now time.Time) (Request, error) {
	r := c.Commands[key]
	out := Request{Command: key, Instruction: r.Instruction}
	profile := r.Profile
	selected := false
	for strings.HasPrefix(body, "-") {
		flag, rest := split(body)
		body = rest
		if flag == "--" {
			break
		}
		switch flag {
		case "-agents":
			a, b := split(body)
			body = b
			n, e := strconv.Atoi(a)
			if e != nil || n < 1 || n > c.MaxAgents || out.Agents != 0 {
				return Request{}, invalid
			}
			out.Agents = n
		case "-look":
			a, b := split(body)
			body = b
			d, e := time.ParseDuration(a)
			if e != nil || d < time.Minute || d > 24*time.Hour || out.WatchUntil != "" {
				return Request{}, invalid
			}
			out.WatchUntil = now.Add(d).UTC().Format(time.RFC3339)
		default:
			if selected {
				return Request{}, invalid
			}
			selected = true
			if flag == "-model" {
				profile, body = split(body)
			} else {
				profile = strings.TrimPrefix(flag, "-")
			}
			if _, ok := c.Profiles[profile]; !ok {
				return Request{}, invalid
			}
		}
	}
	out.Text = body
	out.Profile = c.Profiles[profile]
	if out.Profile.Route == "" {
		out.Profile.Route = "default"
	}
	return out, nil
}

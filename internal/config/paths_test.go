package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestResolveOrderAndPermissions(t *testing.T) {
	envHome := filepath.Join(t.TempDir(), "from-env")
	flagHome := filepath.Join(t.TempDir(), "from-flag")
	t.Setenv(EnvHome, envHome)

	p, err := Resolve("")
	if err != nil {
		t.Fatal(err)
	}
	if p.Home != envHome {
		t.Fatalf("Home = %q, want the environment value %q", p.Home, envHome)
	}

	p, err = Resolve(flagHome)
	if err != nil {
		t.Fatal(err)
	}
	if p.Home != flagHome {
		t.Fatalf("Home = %q, want the flag value %q", p.Home, flagHome)
	}
	for _, dir := range []string{p.Home, p.AccountsDir(), p.DownloadsRoot()} {
		st, err := os.Stat(dir)
		if err != nil {
			t.Fatal(err)
		}
		if st.Mode().Perm() != 0o700 {
			t.Errorf("%s has mode %v, want 0700", dir, st.Mode().Perm())
		}
	}
}

func TestResolveTightensExistingDirectory(t *testing.T) {
	home := filepath.Join(t.TempDir(), "loose")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Resolve(home); err != nil {
		t.Fatal(err)
	}
	st, err := os.Stat(home)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o700 {
		t.Errorf("mode = %v, want 0700", st.Mode().Perm())
	}
}

func TestResolveMakesRelativePathAbsolute(t *testing.T) {
	t.Chdir(t.TempDir())
	p, err := Resolve("data")
	if err != nil {
		t.Fatal(err)
	}
	if !filepath.IsAbs(p.Home) {
		t.Fatalf("Home = %q is not absolute", p.Home)
	}
}

func TestValidAccountID(t *testing.T) {
	valid := []string{"abcd", "a1b2c3", "0000", strings.Repeat("z", 32)}
	invalid := []string{"", "abc", "ABCD", "ab cd", "../ab", "ab/cd", "ab.cd", "..", strings.Repeat("z", 33), "абвг"}
	for _, id := range valid {
		if !ValidAccountID(id) {
			t.Errorf("ValidAccountID(%q) = false", id)
		}
	}
	for _, id := range invalid {
		if ValidAccountID(id) {
			t.Errorf("ValidAccountID(%q) = true", id)
		}
	}
}

func TestAccountPathsStayInsideHome(t *testing.T) {
	p := Paths{Home: "/data"}
	for _, path := range []string{p.AccountDir("abc123"), p.SessionFile("abc123"), p.PeersDB("abc123"), p.DownloadsDir("abc123")} {
		if !strings.HasPrefix(path, "/data/") {
			t.Errorf("%q escapes the data directory", path)
		}
	}
	for _, f := range []func(){
		func() { p.AccountDir("../../etc") },
		func() { p.DownloadsDir("..") },
		func() { p.SessionFile("") },
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Error("an invalid account ID must panic instead of building a path")
				}
			}()
			f()
		}()
	}
}

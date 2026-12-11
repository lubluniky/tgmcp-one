package core

import "testing"

func TestAccessAllows(t *testing.T) {
	cases := []struct {
		access Access
		class  ToolClass
		want   bool
	}{
		{AccessRead, ClassRead, true},
		{AccessRead, ClassWrite, false},
		{AccessRead, ClassDestructive, false},
		{AccessWrite, ClassRead, true},
		{AccessWrite, ClassWrite, true},
		{AccessWrite, ClassDestructive, false},
		{AccessFull, ClassRead, true},
		{AccessFull, ClassWrite, true},
		{AccessFull, ClassDestructive, true},
		// Unknown values allow nothing.
		{Access(""), ClassRead, false},
		{Access("admin"), ClassRead, false},
		{AccessFull, ToolClass(""), false},
		{AccessFull, ToolClass("other"), false},
	}
	for _, c := range cases {
		if got := c.access.Allows(c.class); got != c.want {
			t.Errorf("Access(%q).Allows(%q) = %v, want %v", c.access, c.class, got, c.want)
		}
	}
}

func TestDisplayName(t *testing.T) {
	cases := []struct {
		info AccountInfo
		want string
	}{
		{AccountInfo{ID: "x1", Label: "work", FirstName: "A"}, "work"},
		{AccountInfo{ID: "x1", FirstName: "Ada", LastName: "Lovelace"}, "Ada Lovelace"},
		{AccountInfo{ID: "x1", FirstName: "Ada"}, "Ada"},
		{AccountInfo{ID: "x1", LastName: "Lovelace"}, "Lovelace"},
		{AccountInfo{ID: "x1", Username: "ada"}, "@ada"},
		{AccountInfo{ID: "x1", Phone: "15550001"}, "+15550001"},
		{AccountInfo{ID: "x1"}, "x1"},
	}
	for _, c := range cases {
		if got := c.info.DisplayName(); got != c.want {
			t.Errorf("DisplayName(%+v) = %q, want %q", c.info, got, c.want)
		}
	}
}

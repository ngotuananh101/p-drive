package home

import "testing"

func TestLegacyWorkspaceURL(t *testing.T) {
	for _, tc := range []struct{ connection, folder, query, want string }{
		{"", "", "", "/c/new"},
		{"42", "", "view=grid", "/c/42?view=grid"},
		{"42", "8", "after=a%2Bb&after=z&q=a+b", "/c/42/folders/8?after=a%2Bb&after=z&q=a+b"},
		{"bad", "", "", ""},
		{"42", "0", "", ""},
	} {
		if got := legacyWorkspaceURL(tc.connection, tc.folder, tc.query); got != tc.want {
			t.Errorf("legacyWorkspaceURL(%q, %q, %q) = %q; want %q", tc.connection, tc.folder, tc.query, got, tc.want)
		}
	}
}

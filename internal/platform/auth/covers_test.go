package auth

import "testing"

func TestCovers(t *testing.T) {
	cases := []struct {
		grant, perm string
		want        bool
	}{
		{"**", "webhooks:*", true},
		{"**", "**", true},
		{"**", "modules:write", true},
		{"settings:write:*", "settings:write:*", true},
		{"settings:write:*", "settings:write:com.x.y", true},
		{"settings:write:com.x.y", "settings:write:*", false},
		{"settings:write:*", "modules:write", false},
		{"webhooks:*", "**", false},
		{"webhooks:*", "webhooks:read", true},
		{"webhooks:*", "webhooks:read:extra", false},
		{"modules:read", "modules:write", false},
		{"settings:**", "settings:write:com.x.y", true},
	}
	for _, c := range cases {
		if got := covers(c.grant, c.perm); got != c.want {
			t.Errorf("covers(%q, %q) = %v, want %v", c.grant, c.perm, got, c.want)
		}
	}
}

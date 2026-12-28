package auth

import (
	"context"
	"testing"
)

func TestCapPeerMemberRole(t *testing.T) {
	const uid = "user-1"

	// Without a peer cap on ctx, DB role is returned unchanged.
	if got := CapPeerMemberRole(context.Background(), uid, "owner"); got != "owner" {
		t.Fatalf("uncapped owner = %q, want owner", got)
	}
	if got := CapPeerMemberRole(nil, uid, "admin"); got != "admin" {
		t.Fatalf("nil ctx admin = %q, want admin", got)
	}

	// Cap applies only to the bound userID, never to lookups for other users.
	memberCtx := WithPeerRoleCap(context.Background(), uid, "member")
	if got := CapPeerMemberRole(memberCtx, "user-2", "owner"); got != "owner" {
		t.Fatalf("other user owner = %q, want owner", got)
	}

	cases := []struct {
		grantRole string
		dbRole    string
		want      string
	}{
		{"member", "owner", "member"},
		{"member", "admin", "member"},
		{"member", "member", "member"},
		{"member", "guest", "guest"}, // never elevates
		{"guest", "owner", "guest"},
		{"guest", "admin", "guest"},
		{"guest", "member", "guest"},
		{"guest", "guest", "guest"},
		{"", "owner", "guest"},      // fail-closed
		{"bogus", "admin", "guest"}, // fail-closed
	}
	for _, tc := range cases {
		ctx := WithPeerRoleCap(context.Background(), uid, tc.grantRole)
		if got := CapPeerMemberRole(ctx, uid, tc.dbRole); got != tc.want {
			t.Errorf("CapPeerMemberRole(grant=%q, db=%q) = %q, want %q", tc.grantRole, tc.dbRole, got, tc.want)
		}
	}
}

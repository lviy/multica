package auth

import "context"

type peerRoleCapKey struct{}

type peerRoleCap struct {
	userID    string
	grantRole string
}

// WithPeerRoleCap attaches the upper-bound workspace role granted by an mpt_
// peer access token to ctx so every downstream member lookup enforces the same
// cap regardless of whether it reads middleware context or queries the DB.
func WithPeerRoleCap(ctx context.Context, userID, grantRole string) context.Context {
	return context.WithValue(ctx, peerRoleCapKey{}, peerRoleCap{
		userID:    userID,
		grantRole: grantRole,
	})
}

// CapPeerMemberRole caps dbRole to the upper bound stored on ctx by
// WithPeerRoleCap when userID matches the peer token's bound user. It never
// elevates a database role:
//   - grantRole == "member" -> caps "owner"/"admin" to "member"; keeps "guest"
//   - grantRole == "guest" or unknown -> fails closed to "guest"
//
// Non-peer contexts or lookups for other userIDs return dbRole unchanged.
func CapPeerMemberRole(ctx context.Context, userID, dbRole string) string {
	if ctx == nil || userID == "" {
		return dbRole
	}
	capVal, ok := ctx.Value(peerRoleCapKey{}).(peerRoleCap)
	if !ok || capVal.userID != userID {
		return dbRole
	}
	switch capVal.grantRole {
	case "member":
		if dbRole == "owner" || dbRole == "admin" {
			return "member"
		}
		return dbRole
	default:
		return "guest"
	}
}

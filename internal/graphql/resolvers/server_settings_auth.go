package resolvers

import (
	"context"

	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// requireAdminOrDirectLoopback allows an admin, or a request that comes
// straight from a program on this host (see middleware.IsDirectLoopback).
//
// Only startAPMode uses it. The Raspberry Pi's Wi-Fi recovery and button
// scripts call startAPMode from this host with no credentials, which is the
// same reason startAPMode is in directLoopbackRootFields in auth_gate.go. The
// direct-loopback check is weaker than an identity; see its limits in
// middleware.isDirectLoopbackRequest.
//
// When auth is off, IsDirectLoopback is always false and requireAdmin
// returns nil, so every caller is allowed.
func (r *Resolver) requireAdminOrDirectLoopback(ctx context.Context) error {
	if middleware.IsDirectLoopback(ctx) {
		return nil
	}
	return r.requireAdmin(ctx)
}

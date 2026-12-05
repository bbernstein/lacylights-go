package resolvers

// This file holds per-row tenant access helpers. Each one checks that the
// project a row belongs to is one of the caller's groups.
//
// Rules, in order, for every helper:
//  1. Auth off: allowed, no database read.
//  2. No identity (no session, no approved device): ErrNotAuthenticated.
//  3. System admin: allowed, no database read.
//  4. Read the row's project ID. A database error is returned (wrapped),
//     never treated as allowed. No row, or an empty or NULL project ID:
//     ErrNotAuthorized.
//  5. Load the project. A database error is returned (wrapped). A missing
//     project, a soft-deleted project (except for
//     ensureProjectAccessIncludingDeleted), a project with no group, or a
//     project in a group the caller is not a member of: ErrNotAuthorized.
//
// A row that does not exist and a row in another group's project give the
// same ErrNotAuthorized, so the error does not tell a caller whether an ID
// exists. Because of that, callers must keep their own "not found" result
// for admins and for auth off, and must call the helper before they load or
// change the row.
//
// Each helper checks one row and returns only an error. A field with several
// refs (for example addFixturesToLook, copyFixturesToLooks, addEffectToCue,
// createCue, jumpToOperation) must also make sure all its rows are in the
// same project, so a caller in two groups cannot link one group's row into
// the other group's project. That same-project check is added by the later
// change that first calls these helpers for such a field.
//
// Each check is two small reads (the row, then its project). A field that
// checks many IDs at once (for example the bulk* mutations or
// lookBoardsByIds) should not call a helper once per ID; the change that
// first wires such a field adds a batched check.
//
// The row lookups are raw SQL run on r.db from this package, as the plan for
// this change set out, in the same way other resolvers already use r.db
// directly. That is an exception to the "all database access goes through
// internal/database/" rule in CLAUDE.md. TestTenantAccess_EntityHelpers runs
// every query against the migrated test schema, so a renamed table or column
// fails a test. Moving these lookups into a repository is left to a later
// change if the helpers grow.
//
// The older ensureProjectAccess in auth_resolvers.go does not follow rule 5
// yet: it returns "project not found" for a missing project. It is brought in
// line by the later change that adds the project checks.

import (
	"context"
	"database/sql"
	"fmt"

	"github.com/bbernstein/lacylights-go/internal/middleware"
)

// tenantAccessPrecheck applies rules 1-3. It returns done=true when the
// decision is already made (err is then the answer).
func (r *Resolver) tenantAccessPrecheck(ctx context.Context) (done bool, err error) {
	if r.AuthService == nil || !r.AuthService.IsEnabled() {
		return true, nil
	}
	if !middleware.IsAuthenticated(ctx) {
		return true, ErrNotAuthenticated
	}
	if middleware.IsAdmin(ctx) {
		return true, nil
	}
	return false, nil
}

// ensureRowAccess applies rules 1-5 to the row found by query (one bound
// argument: id, one selected column: the row's project ID).
func (r *Resolver) ensureRowAccess(ctx context.Context, entity, query, id string) error {
	if done, err := r.tenantAccessPrecheck(ctx); done {
		return err
	}

	// NullString, so a row with a NULL project ID is treated like an empty
	// one (ErrNotAuthorized) instead of failing the scan.
	var projectIDs []sql.NullString
	if err := r.db.WithContext(ctx).Raw(query, id).Scan(&projectIDs).Error; err != nil {
		return fmt.Errorf("check %s access: %w", entity, err)
	}
	if len(projectIDs) == 0 || projectIDs[0].String == "" {
		return ErrNotAuthorized
	}
	return r.ensureProjectGroupAccess(ctx, projectIDs[0].String, false)
}

// ensureProjectGroupAccess applies rule 5 to projectID. Callers must have
// applied rules 1-3 first.
func (r *Resolver) ensureProjectGroupAccess(ctx context.Context, projectID string, includeDeleted bool) error {
	find := r.ProjectRepo.FindByID
	if includeDeleted {
		find = r.ProjectRepo.FindByIDIncludingDeleted
	}
	project, err := find(ctx, projectID)
	if err != nil {
		return fmt.Errorf("check project access: %w", err)
	}
	if project == nil || project.GroupID == nil {
		return ErrNotAuthorized
	}
	if !middleware.IsGroupMember(ctx, *project.GroupID) {
		return ErrNotAuthorized
	}
	return nil
}

// ensureProjectAccessIncludingDeleted is like ensureProjectAccess, but it
// also allows a soft-deleted project of one of the caller's groups, and a
// missing project gives ErrNotAuthorized.
func (r *Resolver) ensureProjectAccessIncludingDeleted(ctx context.Context, projectID string) error {
	if done, err := r.tenantAccessPrecheck(ctx); done {
		return err
	}
	return r.ensureProjectGroupAccess(ctx, projectID, true)
}

// ensureLookAccess checks access to a look through its project.
func (r *Resolver) ensureLookAccess(ctx context.Context, lookID string) error {
	return r.ensureRowAccess(ctx, "look", `SELECT project_id FROM looks WHERE id = ?`, lookID)
}

// ensureCueListAccess checks access to a cue list through its project.
func (r *Resolver) ensureCueListAccess(ctx context.Context, cueListID string) error {
	return r.ensureRowAccess(ctx, "cue list", `SELECT project_id FROM cue_lists WHERE id = ?`, cueListID)
}

// ensureCueAccess checks access to a cue through its cue list's project.
func (r *Resolver) ensureCueAccess(ctx context.Context, cueID string) error {
	return r.ensureRowAccess(ctx, "cue",
		`SELECT cl.project_id FROM cues c JOIN cue_lists cl ON cl.id = c.cue_list_id WHERE c.id = ?`, cueID)
}

// ensureFixtureAccess checks access to a fixture instance through its project.
func (r *Resolver) ensureFixtureAccess(ctx context.Context, fixtureID string) error {
	return r.ensureRowAccess(ctx, "fixture", `SELECT project_id FROM fixture_instances WHERE id = ?`, fixtureID)
}

// ensureLookBoardAccess checks access to a look board through its project.
func (r *Resolver) ensureLookBoardAccess(ctx context.Context, lookBoardID string) error {
	return r.ensureRowAccess(ctx, "look board", `SELECT project_id FROM look_boards WHERE id = ?`, lookBoardID)
}

// ensureLookBoardButtonAccess checks access to a look board button through
// its board's project.
func (r *Resolver) ensureLookBoardButtonAccess(ctx context.Context, buttonID string) error {
	return r.ensureRowAccess(ctx, "look board button",
		`SELECT b.project_id FROM look_board_buttons x JOIN look_boards b ON b.id = x.look_board_id WHERE x.id = ?`, buttonID)
}

// ensureEffectAccess checks access to an effect through its project.
func (r *Resolver) ensureEffectAccess(ctx context.Context, effectID string) error {
	return r.ensureRowAccess(ctx, "effect", `SELECT project_id FROM effects WHERE id = ?`, effectID)
}

// ensurePreviewSessionAccess checks access to a preview session through its
// project.
func (r *Resolver) ensurePreviewSessionAccess(ctx context.Context, sessionID string) error {
	return r.ensureRowAccess(ctx, "preview session", `SELECT project_id FROM preview_sessions WHERE id = ?`, sessionID)
}

// ensureOperationAccess checks access to an undo/redo operation through its
// project.
func (r *Resolver) ensureOperationAccess(ctx context.Context, operationID string) error {
	return r.ensureRowAccess(ctx, "operation", `SELECT project_id FROM operations WHERE id = ?`, operationID)
}

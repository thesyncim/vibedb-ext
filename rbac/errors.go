package rbac

import (
	"errors"
	"fmt"
	"strings"

	sqlast "github.com/thesyncim/vibedb-ext/sql"
)

const (
	// MaxCatalogRoles bounds the SQL role catalog size.
	MaxCatalogRoles = 256
	// MaxObjectNameBytes bounds SQL role and object names inside RBAC snapshots.
	MaxObjectNameBytes = 1<<16 - 1
	// MaxRBACSnapshotBytes bounds the encoded framed RBAC snapshot size.
	MaxRBACSnapshotBytes = 4 << 20
	// SCRAMDefaultIterations is the minimum and default PBKDF2-SHA-256 iteration count.
	SCRAMDefaultIterations = 4096
	// SCRAMMinSaltBytes is the minimum SCRAM-SHA-256 salt length in bytes.
	SCRAMMinSaltBytes = 16
)

var (
	// ErrPermissionDenied reports an operation refused by SQL role-based access
	// control (PostgreSQL SQLSTATE 42501).
	ErrPermissionDenied = errors.New("vibedb: permission denied")
	// ErrRoleNotFound reports a statement naming a SQL role absent from the
	// catalog (PostgreSQL SQLSTATE 42704).
	ErrRoleNotFound = errors.New("vibedb: role does not exist")
	// ErrRoleExists reports CREATE ROLE without IF NOT EXISTS naming an
	// existing role (PostgreSQL SQLSTATE 42710).
	ErrRoleExists = errors.New("vibedb: role already exists")
	// ErrRoleCycle reports a role membership grant that would create a cycle
	// (PostgreSQL SQLSTATE 0LP01).
	ErrRoleCycle = errors.New("vibedb: role membership cycle detected")
	// ErrTooManyRoles bounds the SQL role catalog.
	ErrTooManyRoles = errors.New("vibedb: SQL catalog exceeds the role-count bound")
	// ErrRBACCASConflict reports a SaveCAS generation mismatch. Callers should
	// reload the latest RBACCatalogSnapshot and retry their mutation.
	ErrRBACCASConflict = errors.New("vibedb: RBAC catalog CAS conflict")
	// ErrCorruptRBACState reports a persisted RBAC snapshot that failed
	// checksum, JSON, or invariant validation.
	ErrCorruptRBACState = errors.New("vibedb: corrupt RBAC catalog state")
	// ErrInvalidRBACConfig reports an invalid RBAC store configuration.
	ErrInvalidRBACConfig = errors.New("vibedb: invalid RBAC store configuration")
	// ErrDependentObjects reports RESTRICT preventing removal of a role or object
	// referenced by active grants or default privileges.
	ErrDependentObjects = errors.New("vibedb: dependent SQL objects exist")
	// ErrTableNotFound reports a grant or revoke naming a missing table.
	ErrTableNotFound = errors.New("vibedb: SQL table does not exist")
	// ErrSequenceNotFound reports a grant or revoke naming a missing sequence.
	ErrSequenceNotFound = errors.New("vibedb: SQL sequence does not exist")
)

// PermissionDeniedError is a typed RBAC refusal carrying PostgreSQL SQLSTATE
// 42501 and unwrapping to ErrPermissionDenied.
type PermissionDeniedError struct {
	Detail string
}

func (e *PermissionDeniedError) Error() string {
	if e == nil || e.Detail == "" {
		return ErrPermissionDenied.Error()
	}
	return fmt.Sprintf("%v: %s", ErrPermissionDenied, e.Detail)
}

func (e *PermissionDeniedError) Unwrap() error { return ErrPermissionDenied }

// SQLState returns PostgreSQL SQLSTATE 42501 (insufficient_privilege).
func (e *PermissionDeniedError) SQLState() string { return "42501" }

func permissionDeniedError(role, table string, need uint8) error {
	return &PermissionDeniedError{
		Detail: fmt.Sprintf("role %q lacks %s privilege on %q", role, FormatPrivilegeMask(need), table),
	}
}

func superuserDeniedError(role, action string) error {
	return &PermissionDeniedError{
		Detail: fmt.Sprintf("role %q must be superuser to execute %s", role, action),
	}
}

// RoleInfo describes one SQL role suitable for pg_catalog.pg_roles,
// pg_catalog.pg_auth_members, and psql \du.
type RoleInfo struct {
	OID         int64
	Name        string
	Superuser   bool
	Inherit     bool
	CreateRole  bool
	CreateDB    bool
	CanLogin    bool
	Replication bool
	BypassRLS   bool
	ConnLimit   int32
	HasPassword bool
	ValidUntil  string
	MemberOf    []string
}

// FormatPrivilegeMask renders a privilege bitmask as a comma-separated list of
// SQL privilege names (or "NONE" when mask is 0).
func FormatPrivilegeMask(mask uint8) string {
	var parts []string
	if mask&uint8(sqlast.PrivSelect) != 0 {
		parts = append(parts, "SELECT")
	}
	if mask&uint8(sqlast.PrivInsert) != 0 {
		parts = append(parts, "INSERT")
	}
	if mask&uint8(sqlast.PrivUpdate) != 0 {
		parts = append(parts, "UPDATE")
	}
	if mask&uint8(sqlast.PrivDelete) != 0 {
		parts = append(parts, "DELETE")
	}
	if mask&uint8(sqlast.PrivTruncate) != 0 {
		parts = append(parts, "TRUNCATE")
	}
	if mask&uint8(sqlast.PrivReferences) != 0 {
		parts = append(parts, "REFERENCES")
	}
	if mask&uint8(sqlast.PrivCreate) != 0 {
		parts = append(parts, "CREATE")
	}
	if mask&uint8(sqlast.PrivUsage) != 0 {
		parts = append(parts, "USAGE")
	}
	if len(parts) == 0 {
		return "NONE"
	}
	return strings.Join(parts, ", ")
}

func checkCatalogRoleCount(n int) error {
	if n > MaxCatalogRoles {
		return fmt.Errorf("%w: %d roles exceeds maximum %d", ErrTooManyRoles, n, MaxCatalogRoles)
	}
	return nil
}

func eqFoldASCII(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	if a == b {
		return true
	}
	for i := range len(a) {
		ca, cb := a[i], b[i]
		if ca == cb {
			continue
		}
		la := ca | 0x20
		if la != cb|0x20 || la-'a' > 'z'-'a' {
			return false
		}
	}
	return true
}

type oidAllocator struct {
	used map[int64]string
}

func newOIDAllocator() *oidAllocator {
	return &oidAllocator{used: make(map[int64]string)}
}

// oidFor returns a deterministic, collision-free PostgreSQL-style OID in
// [16384, 2147483647] for key.
func (a *oidAllocator) oidFor(key string) int64 {
	const (
		fnvOffset32 = 2166136261
		fnvPrime32  = 16777619
		minOID      = 16384
		span        = 2147483647 - minOID
	)
	if a.used == nil {
		a.used = make(map[int64]string)
	}
	h := uint32(fnvOffset32)
	for i := range len(key) {
		h ^= uint32(key[i])
		h *= fnvPrime32
	}
	oid := int64(minOID) + int64(h)%int64(span)
	for {
		existing, taken := a.used[oid]
		if !taken {
			a.used[oid] = key
			return oid
		}
		if existing == key {
			return oid
		}
		oid++
		if oid >= 2147483647 {
			oid = minOID
		}
	}
}

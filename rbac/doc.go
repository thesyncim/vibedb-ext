// Package rbac implements a pure, driver-independent SQL role-based access
// control (RBAC) engine:
//
//   - Canonical catalog snapshots (RBACCatalogSnapshot) with SHA-256 framed JSON codecs
//   - Transitive role-membership graph compilation and O(1) lock-free privilege checks (CompiledRBAC)
//   - Pure AST privilege extraction for SQL statements (ExtractStatementRBAC)
//   - Pure copy-on-write DDL mutation helpers (ApplyCreateRole, ApplyAlterRole, ApplyDropRole, ApplyGrant, ApplyRevoke)
//   - PostgreSQL-format SCRAM-SHA-256 password verifier generation, parsing, and VALID UNTIL parsing
//   - Reusable role metadata JSON codec helpers backed by vibejson
//   - Linearizable CAS persistence stores (MemoryRBACStore and FileRBACStore using vibekit/filelock)
package rbac

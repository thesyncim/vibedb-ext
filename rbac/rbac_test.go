package rbac

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thesyncim/vibedb-ext/alloctest"
	sqlast "github.com/thesyncim/vibedb-ext/sql"
	"github.com/thesyncim/vibejson"
)

func TestSCRAMAndValidUntil(t *testing.T) {
	h, err := HashSCRAMSHA256("s3cr3t-pass")
	if err != nil {
		t.Fatalf("HashSCRAMSHA256: %v", err)
	}
	salt, iter, stored, server, err := ParseSCRAMSHA256(h)
	if err != nil {
		t.Fatalf("ParseSCRAMSHA256: %v", err)
	}
	if iter != SCRAMDefaultIterations || len(salt) != SCRAMMinSaltBytes || len(stored) != 32 || len(server) != 32 {
		t.Fatalf("unexpected SCRAM parts: iter=%d salt=%d stored=%d server=%d", iter, len(salt), len(stored), len(server))
	}
	if norm, err := NormalizeSCRAMPassword(h); err != nil || norm != h {
		t.Fatalf("NormalizeSCRAMPassword(hash) = (%q, %v), want unchanged", norm, err)
	}
	if _, err := NormalizeSCRAMPassword(""); err == nil {
		t.Fatal("expected error for empty password")
	}
	for _, bad := range []string{
		"PLAIN$foo",
		"SCRAM-SHA-256$bad",
		"SCRAM-SHA-256$4096:salt$a:b$extra",
		"SCRAM-SHA-256$100:AAAAAAAAAAAAAAAAAAAAAA==$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
		"SCRAM-SHA-256$4096:short$AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=",
	} {
		if _, _, _, _, err := ParseSCRAMSHA256(bad); err == nil {
			t.Fatalf("expected error for malformed SCRAM %q", bad)
		}
	}

	if ts, err := ParseValidUntil("infinity"); err != nil || ts != nil {
		t.Fatalf("ParseValidUntil(infinity) = (%v, %v), want (nil, nil)", ts, err)
	}
	if ts, err := ParseValidUntil("2030-05-01 12:30:00Z"); err != nil || ts == nil || ts.Year() != 2030 {
		t.Fatalf("ParseValidUntil valid failed: ts=%v err=%v", ts, err)
	}
	if _, err := ParseValidUntil("not-a-timestamp"); err == nil {
		t.Fatal("expected error for invalid VALID UNTIL")
	}
}

type roleMetaCodec struct {
	meta RoleMeta
}

func (r roleMetaCodec) MarshalVibeJSON(w vibejson.TrustedAppender) vibejson.TrustedAppender {
	return AppendRoleMeta(w, &r.meta)
}

func (r *roleMetaCodec) UnmarshalVibeJSON(c vibejson.DecodeCursor) (vibejson.DecodeCursor, error) {
	err := DecodeRoleMeta(&c, &r.meta)
	return c, err
}

func TestRoleMetaCodecAndValidation(t *testing.T) {
	if err := ValidateCatalogRoleName("alice"); err != nil {
		t.Fatalf("ValidateCatalogRoleName(alice): %v", err)
	}
	for _, bad := range []string{"", "PUBLIC", "public"} {
		if err := ValidateCatalogRoleName(bad); err == nil {
			t.Fatalf("expected error for role name %q", bad)
		}
	}
	var nilMeta *RoleMeta
	if nilMeta.EffectiveConnLimit() != -1 {
		t.Fatalf("nil EffectiveConnLimit = %d, want -1", nilMeta.EffectiveConnLimit())
	}

	hash, err := HashSCRAMSHA256("pw-1")
	if err != nil {
		t.Fatal(err)
	}
	orig := RoleMeta{
		Superuser:    true,
		Login:        true,
		CreateDB:     true,
		CreateRole:   true,
		NoInherit:    true,
		BypassRLS:    true,
		Replication:  true,
		HasConnLimit: true,
		ConnLimit:    7,
		PasswordHash: hash,
		ValidUntil:   "2035-01-01T00:00:00Z",
		InRoles:      []string{"admins", "devs"},
	}
	raw, err := vibejson.Marshal(&roleMetaCodec{meta: orig})
	if err != nil {
		t.Fatalf("vibejson.Marshal: %v", err)
	}
	var decoded roleMetaCodec
	if err := vibejson.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("DecodeRoleMeta: %v (raw=%s)", err, raw)
	}
	if decoded.meta.EffectiveConnLimit() != 7 || decoded.meta.PasswordHash != hash || !slices.Equal(decoded.meta.InRoles, orig.InRoles) || !decoded.meta.Superuser || !decoded.meta.NoInherit {
		t.Fatalf("decoded mismatch: got %+v want %+v", decoded.meta, orig)
	}
	cp := orig.Clone()
	cp.InRoles[0] = "mutated"
	if orig.InRoles[0] != "admins" {
		t.Fatal("RoleMeta.Clone did not deep copy InRoles")
	}

	// Unknown and duplicate fields fail closed.
	for _, bad := range []string{`{"bogus":true}`, `{"login":true,"login":false}`, `{"connlimit":-5}`} {
		var tmp roleMetaCodec
		if err := vibejson.Unmarshal([]byte(bad), &tmp); err == nil {
			t.Fatalf("expected error decoding %s", bad)
		}
	}
}

func TestSnapshotCodecValidationAndCycles(t *testing.T) {
	pw, err := HashSCRAMSHA256("pw")
	if err != nil {
		t.Fatal(err)
	}
	snap := RBACCatalogSnapshot{
		Generation: 3,
		Roles: []RBACRole{
			{Name: "reader", Inherit: true, ConnLimit: -1},
			{Name: "app", CanLogin: true, Inherit: true, ConnLimit: 5, PasswordHash: pw, MemberOf: []string{"reader", "reader"}},
		},
		Grants: []RBACGrant{
			{Grantee: "reader", ObjectKind: RBACObjectTable, ObjectName: "orders", Privileges: uint8(sqlast.PrivSelect)},
			{Grantee: sqlast.PublicRole, ObjectKind: RBACObjectTable, ObjectName: "ref", Privileges: uint8(sqlast.PrivSelect)},
		},
		DefaultPrivileges: []RBACDefaultPrivilege{
			{OwnerRole: "reader", Schema: "public", ObjectKind: RBACObjectTable, Grantee: "app", Privileges: uint8(sqlast.PrivSelect)},
		},
	}
	frame, err := EncodeCheckedRBACSnapshot(snap)
	if err != nil {
		t.Fatalf("EncodeCheckedRBACSnapshot: %v", err)
	}
	got, err := DecodeCheckedRBACSnapshot(frame)
	if err != nil {
		t.Fatalf("DecodeCheckedRBACSnapshot: %v", err)
	}
	if got.Generation != 3 || len(got.Roles) != 2 || len(got.Roles[0].MemberOf) != 1 {
		t.Fatalf("unexpected decoded snapshot: %+v", got)
	}
	// Deterministic canonical encoding.
	frame2, err := EncodeCheckedRBACSnapshot(got)
	if err != nil || !bytes.Equal(frame, frame2) {
		t.Fatalf("non-canonical snapshot encoding: err=%v", err)
	}

	// Corrupt checksum byte.
	corrupt := slices.Clone(frame)
	corrupt[0] ^= 0x01
	if _, err := DecodeCheckedRBACSnapshot(corrupt); !errors.Is(err, ErrCorruptRBACState) {
		t.Fatalf("expected ErrCorruptRBACState, got %v", err)
	}
	if _, err := DecodeCheckedRBACSnapshot([]byte("short")); !errors.Is(err, ErrCorruptRBACState) {
		t.Fatalf("expected ErrCorruptRBACState for truncated frame, got %v", err)
	}

	// Membership cycle detection.
	cycleSnap := RBACCatalogSnapshot{
		Roles: []RBACRole{
			{Name: "a", Inherit: true, MemberOf: []string{"b"}},
			{Name: "b", Inherit: true, MemberOf: []string{"a"}},
		},
	}
	if err := cycleSnap.Validate(); !errors.Is(err, ErrRoleCycle) {
		t.Fatalf("expected ErrRoleCycle, got %v", err)
	}
}

func TestCompiledRBACInheritanceAndZeroAlloc(t *testing.T) {
	pw, err := HashSCRAMSHA256("pw")
	if err != nil {
		t.Fatal(err)
	}
	exp := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	snap := RBACCatalogSnapshot{
		Generation: 1,
		Roles: []RBACRole{
			{Name: "admin", Superuser: true, CanLogin: true, Inherit: true, ConnLimit: -1, PasswordHash: pw},
			{Name: "manager", CreateRole: true, Inherit: true, ConnLimit: -1},
			{Name: "base", Inherit: true, ConnLimit: -1},
			{Name: "mid_noinherit", Inherit: false, ConnLimit: -1, MemberOf: []string{"base"}},
			{Name: "worker", CanLogin: true, Inherit: true, ConnLimit: -1, PasswordHash: pw, ValidUntil: &exp, MemberOf: []string{"mid_noinherit"}},
			{Name: "leaf_inherit", CanLogin: true, Inherit: true, ConnLimit: -1, MemberOf: []string{"base"}},
		},
		Grants: []RBACGrant{
			{Grantee: "base", ObjectKind: RBACObjectTable, ObjectName: "t1", Privileges: uint8(sqlast.PrivSelect)},
			{Grantee: "base", ObjectKind: RBACObjectSequence, ObjectName: "s1", Privileges: uint8(sqlast.PrivUsage)},
			{Grantee: sqlast.PublicRole, ObjectKind: RBACObjectTable, ObjectName: "pub_t", Privileges: uint8(sqlast.PrivSelect)},
		},
	}
	compiled := CompileRBACWithOptions(snap, CompileOptions{
		IsVirtualTable: func(name string) bool { return name == "pg_catalog.pg_roles" },
	})

	// Superuser bypasses checks.
	if err := compiled.CheckTablePrivilege("admin", "secret", uint8(sqlast.PrivDelete)); err != nil {
		t.Fatalf("admin should bypass: %v", err)
	}
	// leaf_inherit gets base's SELECT and PUBLIC.
	if err := compiled.CheckTablePrivilege("leaf_inherit", "t1", uint8(sqlast.PrivSelect)); err != nil {
		t.Fatalf("leaf_inherit should inherit t1 SELECT: %v", err)
	}
	if err := compiled.CheckObjectPrivilege("leaf_inherit", RBACObjectSequence, "s1", uint8(sqlast.PrivUsage)); err != nil {
		t.Fatalf("leaf_inherit should inherit s1 USAGE: %v", err)
	}
	if err := compiled.CheckTablePrivilege("leaf_inherit", "pub_t", uint8(sqlast.PrivSelect)); err != nil {
		t.Fatalf("leaf_inherit should receive PUBLIC SELECT: %v", err)
	}
	// worker traverses through mid_noinherit: NOINHERIT blocks privilege inheritance but allows SET ROLE.
	if err := compiled.CheckTablePrivilege("worker", "t1", uint8(sqlast.PrivSelect)); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("worker should NOT inherit through NOINHERIT mid_noinherit: %v", err)
	}
	var pde *PermissionDeniedError
	if err := compiled.CheckTablePrivilege("worker", "t1", uint8(sqlast.PrivSelect)); !errors.As(err, &pde) || pde.SQLState() != "42501" {
		t.Fatalf("expected PermissionDeniedError 42501, got %T %v", err, err)
	}
	if err := compiled.CanSetRole("worker", "worker", "base"); err != nil {
		t.Fatalf("worker should be able to SET ROLE base transitively: %v", err)
	}
	// Virtual table hook.
	if err := compiled.CheckTablePrivilege("worker", "pg_catalog.pg_roles", uint8(sqlast.PrivSelect)); err != nil {
		t.Fatalf("virtual table SELECT should succeed: %v", err)
	}
	// CheckRoleAdmin.
	if err := compiled.CheckRoleAdmin("manager", false, "CREATE ROLE"); err != nil {
		t.Fatalf("manager should create non-superuser role: %v", err)
	}
	if err := compiled.CheckRoleAdmin("manager", true, "CREATE ROLE"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("manager must not touch superuser: %v", err)
	}
	// CanAuthenticate respects expiry.
	if _, ok := compiled.CanAuthenticate("worker", exp.Add(-time.Hour)); !ok {
		t.Fatal("worker should authenticate before expiry")
	}
	if _, ok := compiled.CanAuthenticate("worker", exp.Add(time.Hour)); ok {
		t.Fatal("worker must not authenticate after expiry")
	}
	// RoleInfos sorted with stable OIDs.
	infos := compiled.RoleInfos()
	if len(infos) != len(snap.Roles) || infos[0].Name != "admin" || infos[0].OID < 16384 {
		t.Fatalf("unexpected RoleInfos: %+v", infos)
	}

	if !isRaceDetector() {
		if allocs := alloctest.PerRun(200, func() {
			if err := compiled.CheckTablePrivilege("leaf_inherit", "t1", uint8(sqlast.PrivSelect)); err != nil {
				panic(err)
			}
		}); allocs != 0 {
			t.Fatalf("CheckTablePrivilege warm allocs = %v, want 0", allocs)
		}
	}
}

func TestMutationsAndStatementExtraction(t *testing.T) {
	v := RBACObjectValidator{
		RelationExists: func(name string) bool { return name == "orders" || name == "orders_v2" },
		SequenceExists: func(name string) bool { return name == "order_seq" },
		SchemaExists:   func(name string) bool { return name == "public" },
		DatabaseExists: func(name string) bool { return name == "appdb" },
	}
	var snap RBACCatalogSnapshot

	// CREATE ROLE alice & bob via parsed SQL.
	for _, q := range []string{
		"CREATE ROLE bob",
		"CREATE ROLE charlie",
		"CREATE USER alice WITH PASSWORD 'secret-pw' IN ROLE bob",
		"ALTER ROLE alice CONNECTION LIMIT 12",
		"GRANT SELECT, INSERT ON orders TO bob",
		"GRANT charlie TO alice",
	} {
		st, err := sqlast.ParseStatement(q)
		if err != nil {
			t.Fatalf("parse %q: %v", q, err)
		}
		var changed bool
		switch st.Kind {
		case sqlast.KindCreateRole:
			snap, changed, err = ApplyCreateRole(snap, st.CreateRole)
		case sqlast.KindAlterRole:
			snap, changed, err = ApplyAlterRole(snap, st.AlterRole)
		case sqlast.KindGrant:
			snap, changed, err = ApplyGrant(snap, st.Grant, v)
		}
		if err != nil || !changed {
			t.Fatalf("apply %q: changed=%v err=%v", q, changed, err)
		}
	}

	// Cycle check via GRANT alice TO bob.
	cycleSt, err := sqlast.ParseStatement("GRANT alice TO bob")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ApplyGrant(snap, cycleSt.Grant, v); !errors.Is(err, ErrRoleCycle) {
		t.Fatalf("expected ErrRoleCycle, got %v", err)
	}

	// Rename & remove object grants.
	snap, changed := ApplyRenameObjectGrants(snap, RBACObjectTable, "orders", "orders_v2")
	if !changed {
		t.Fatal("expected rename to change grants")
	}
	// Dependent grant blocks DROP ROLE bob.
	dropBob, _ := sqlast.ParseStatement("DROP ROLE bob")
	if _, _, err := ApplyDropRole(snap, dropBob.DropRole, "alice"); !errors.Is(err, ErrDependentObjects) {
		t.Fatalf("expected ErrDependentObjects dropping bob, got %v", err)
	}
	// Active role cannot drop itself.
	dropAlice, _ := sqlast.ParseStatement("DROP ROLE alice")
	if _, _, err := ApplyDropRole(snap, dropAlice.DropRole, "alice"); !errors.Is(err, ErrPermissionDenied) {
		t.Fatalf("expected ErrPermissionDenied dropping active role, got %v", err)
	}

	// ExtractStatementRBAC checks.
	selSt, _ := sqlast.ParseStatement("SELECT a FROM orders")
	selPlan := ExtractStatementRBAC(selSt)
	if selPlan.Superuser || len(selPlan.Checks) != 1 || selPlan.Checks[0].Table != "orders" || selPlan.Checks[0].Priv != uint8(sqlast.PrivSelect) {
		t.Fatalf("unexpected SELECT plan: %+v", selPlan)
	}
	updSt, _ := sqlast.ParseStatement("UPDATE orders SET a = 1 WHERE id = 2")
	updPlan := ExtractStatementRBAC(updSt)
	if updPlan.Superuser || len(updPlan.Checks) != 1 || updPlan.Checks[0].Priv != uint8(sqlast.PrivUpdate|sqlast.PrivSelect) {
		t.Fatalf("unexpected UPDATE plan: %+v", updPlan)
	}
	ddlSt, _ := sqlast.ParseStatement("CREATE TABLE foo (id INT)")
	ddlPlan := ExtractStatementRBAC(ddlSt)
	if !ddlPlan.Superuser {
		t.Fatalf("CREATE TABLE should require superuser: %+v", ddlPlan)
	}
	ctrlPlan := ExtractStatementRBAC(dropAlice)
	if !ctrlPlan.IsRBACControl || !ctrlPlan.RoleAdmin {
		t.Fatalf("DROP ROLE should mark IsRBACControl and RoleAdmin: %+v", ctrlPlan)
	}
	// Virtual table skipped.
	vSt, _ := sqlast.ParseStatement("SELECT * FROM pg_catalog.pg_roles")
	vPlan := ExtractStatementRBACWithVirtualCheck(vSt, func(n string) bool { return n == "pg_catalog.pg_roles" })
	if len(vPlan.Checks) != 0 {
		t.Fatalf("expected virtual table check skipped, got %+v", vPlan)
	}
}

func isTestVirtualTable(name string) bool {
	return name == "pg_catalog.pg_roles"
}

func TestPopulateStatementRBACIntoZeroAlloc(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want []RBACRequirement
	}{
		{
			name: "select",
			sql:  "SELECT id FROM orders WHERE id = 1",
			want: []RBACRequirement{{Table: "orders", Priv: uint8(sqlast.PrivSelect)}},
		},
		{
			name: "insert",
			sql:  "INSERT INTO orders (id) VALUES (1)",
			want: []RBACRequirement{{Table: "orders", Priv: uint8(sqlast.PrivInsert)}},
		},
		{
			name: "update",
			sql:  "UPDATE orders SET id = 2 WHERE id = 1",
			want: []RBACRequirement{{Table: "orders", Priv: uint8(sqlast.PrivUpdate | sqlast.PrivSelect)}},
		},
		{
			name: "delete",
			sql:  "DELETE FROM orders WHERE id = 1",
			want: []RBACRequirement{{Table: "orders", Priv: uint8(sqlast.PrivDelete | sqlast.PrivSelect)}},
		},
		{
			name: "correlated_exists_select",
			sql:  "SELECT id FROM orders WHERE EXISTS (SELECT 1 FROM items WHERE items.order_id = orders.id)",
			want: []RBACRequirement{
				{Table: "orders", Priv: uint8(sqlast.PrivSelect)},
				{Table: "items", Priv: uint8(sqlast.PrivSelect)},
			},
		},
		{
			name: "correlated_exists_update",
			sql:  "UPDATE orders SET id = 2 WHERE EXISTS (SELECT 1 FROM items WHERE items.order_id = orders.id)",
			want: []RBACRequirement{
				{Table: "orders", Priv: uint8(sqlast.PrivUpdate | sqlast.PrivSelect)},
				{Table: "items", Priv: uint8(sqlast.PrivSelect)},
			},
		},
		{
			name: "correlated_exists_delete",
			sql:  "DELETE FROM orders WHERE EXISTS (SELECT 1 FROM items WHERE items.order_id = orders.id)",
			want: []RBACRequirement{
				{Table: "orders", Priv: uint8(sqlast.PrivDelete | sqlast.PrivSelect)},
				{Table: "items", Priv: uint8(sqlast.PrivSelect)},
			},
		},
		{
			name: "with_cte",
			sql:  "WITH recent AS (SELECT id FROM orders) SELECT r.id FROM recent r JOIN items i ON i.order_id = r.id",
			want: []RBACRequirement{
				{Table: "items", Priv: uint8(sqlast.PrivSelect)},
				{Table: "orders", Priv: uint8(sqlast.PrivSelect)},
			},
		},
	}

	var dst StatementRBACPlan
	dst.Checks = make([]RBACRequirement, 0, 8)

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			st, err := sqlast.ParseStatement(tc.sql)
			if err != nil {
				t.Fatalf("parse %q: %v", tc.sql, err)
			}
			// Mark stale flags to verify full reset on reuse.
			dst.Superuser = true
			dst.RoleAdmin = true
			dst.TouchSuper = true
			dst.Action = "stale"
			dst.IsRBACControl = true
			dst.WritesInWith = true

			PopulateStatementRBACInto(&dst, st, isTestVirtualTable)
			if dst.Superuser || dst.RoleAdmin || dst.TouchSuper || dst.Action != "" || dst.IsRBACControl || dst.WritesInWith {
				t.Fatalf("stale flags not cleared: %+v", dst)
			}
			if !slices.Equal(dst.Checks, tc.want) {
				t.Fatalf("checks = %+v, want %+v", dst.Checks, tc.want)
			}

			if !isRaceDetector() {
				if allocs := testing.AllocsPerRun(200, func() {
					PopulateStatementRBACInto(&dst, st, isTestVirtualTable)
				}); allocs != 0 {
					t.Fatalf("%s PopulateStatementRBACInto allocs = %.2f, want 0.00", tc.name, allocs)
				}
			}
		})
	}

	// Nil statement clears destination cleanly with 0 allocs.
	dst.Superuser = true
	dst.RoleAdmin = true
	dst.TouchSuper = true
	dst.Action = "stale"
	dst.IsRBACControl = true
	dst.WritesInWith = true
	PopulateStatementRBACInto(&dst, nil, isTestVirtualTable)
	if len(dst.Checks) != 0 || dst.Superuser || dst.RoleAdmin || dst.TouchSuper || dst.Action != "" || dst.IsRBACControl || dst.WritesInWith {
		t.Fatalf("nil statement did not clear dst: %+v", dst)
	}
	if !isRaceDetector() {
		vSt, err := sqlast.ParseStatement("SELECT * FROM pg_catalog.pg_roles")
		if err != nil {
			t.Fatal(err)
		}
		if allocs := testing.AllocsPerRun(200, func() {
			p := ExtractStatementRBACWithVirtualCheck(vSt, isTestVirtualTable)
			if len(p.Checks) != 0 {
				panic("unexpected checks")
			}
		}); allocs != 0 {
			t.Fatalf("ExtractStatementRBACWithVirtualCheck (0 checks) allocs = %.2f, want 0.00", allocs)
		}
	}

	// Verify data-modifying WITH sets WritesInWith and extracts inner mutation checks,
	// and subsequent PopulateStatementRBACInto clears WritesInWith cleanly.
	wSt, err := sqlast.ParseStatement("WITH moved AS (DELETE FROM orders WHERE id = 1 RETURNING id) SELECT id FROM moved")
	if err != nil {
		t.Fatalf("parse data-modifying WITH: %v", err)
	}
	PopulateStatementRBACInto(&dst, wSt, isTestVirtualTable)
	if !dst.WritesInWith {
		t.Fatalf("expected WritesInWith = true, got %+v", dst)
	}
	wantWith := []RBACRequirement{{Table: "orders", Priv: uint8(sqlast.PrivDelete | sqlast.PrivSelect)}}
	if !slices.Equal(dst.Checks, wantWith) {
		t.Fatalf("data-modifying WITH checks = %+v, want %+v", dst.Checks, wantWith)
	}
	extPlan := ExtractStatementRBACWithVirtualCheck(wSt, isTestVirtualTable)
	if !extPlan.WritesInWith || !slices.Equal(extPlan.Checks, wantWith) {
		t.Fatalf("ExtractStatementRBACWithVirtualCheck WITH mismatch: %+v", extPlan)
	}
	// Mutating extPlan.Checks must not affect pooled scratch slice.
	extPlan.Checks[0].Table = "mutated"
	extPlan2 := ExtractStatementRBACWithVirtualCheck(wSt, isTestVirtualTable)
	if !slices.Equal(extPlan2.Checks, wantWith) {
		t.Fatalf("ExtractStatementRBACWithVirtualCheck aliased pooled slice: %+v", extPlan2)
	}
}

func TestMemoryAndFileRBACStoreCAS(t *testing.T) {
	ctx := context.Background()
	mem := NewMemoryRBACStore()
	runStoreCASTest(t, ctx, mem)

	if _, err := NewFileRBACStore(""); !errors.Is(err, ErrInvalidRBACConfig) {
		t.Fatalf("expected ErrInvalidRBACConfig for empty path, got %v", err)
	}
	path := filepath.Join(t.TempDir(), "rbac.json")
	fs1, err := NewFileRBACStore(path)
	if err != nil {
		t.Fatal(err)
	}
	runStoreCASTest(t, ctx, fs1)

	// Reopen from another handle and verify durability.
	fs2, err := NewFileRBACStore(path)
	if err != nil {
		t.Fatal(err)
	}
	loaded, err := fs2.Load(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Generation != 2 || len(loaded.Roles) != 2 {
		t.Fatalf("reopened snapshot mismatch: %+v", loaded)
	}

	// Concurrent CAS writers across two handles on same path.
	var winners atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			st := fs1
			if id%2 == 1 {
				st = fs2
			}
			next := loaded.Clone()
			next.Generation = 3
			next.Roles = append(next.Roles, RBACRole{Name: "r" + string(rune('a'+id)), Inherit: true, ConnLimit: -1})
			if _, err := st.SaveCAS(ctx, 2, next); err == nil {
				winners.Add(1)
			} else if !errors.Is(err, ErrRBACCASConflict) {
				t.Errorf("unexpected CAS error: %v", err)
			}
		}(i)
	}
	wg.Wait()
	if winners.Load() != 1 {
		t.Fatalf("expected exactly 1 CAS winner, got %d", winners.Load())
	}
}

func runStoreCASTest(t *testing.T, ctx context.Context, st RBACStore) {
	t.Helper()
	gen, err := st.Generation(ctx)
	if err != nil || gen != 0 {
		t.Fatalf("initial Generation = (%d, %v), want (0, nil)", gen, err)
	}
	snap1 := RBACCatalogSnapshot{
		Generation: 1,
		Roles:      []RBACRole{{Name: "alice", Inherit: true, ConnLimit: -1}},
	}
	saved, err := st.SaveCAS(ctx, 0, snap1)
	if err != nil || saved.Generation != 1 {
		t.Fatalf("SaveCAS 0->1 failed: %+v err=%v", saved, err)
	}
	// Stale expectedGen returns ErrRBACCASConflict.
	snap2 := snap1.Clone()
	snap2.Generation = 2
	snap2.Roles = append(snap2.Roles, RBACRole{Name: "bob", Inherit: true, ConnLimit: -1})
	if _, err := st.SaveCAS(ctx, 0, snap2); !errors.Is(err, ErrRBACCASConflict) {
		t.Fatalf("expected ErrRBACCASConflict on stale gen, got %v", err)
	}
	// Wrong next generation returns ErrRBACCASConflict.
	bad := snap1.Clone()
	bad.Generation = 5
	if _, err := st.SaveCAS(ctx, 1, bad); !errors.Is(err, ErrRBACCASConflict) {
		t.Fatalf("expected ErrRBACCASConflict on skipped gen, got %v", err)
	}
	if _, err := st.SaveCAS(ctx, 1, snap2); err != nil {
		t.Fatalf("SaveCAS 1->2 failed: %v", err)
	}
}

func TestExtractStatementRBACNestedMutationCTE(t *testing.T) {
	hasCheck := func(plan StatementRBACPlan, table string, want sqlast.TablePrivilege) bool {
		for _, c := range plan.Checks {
			if c.Table == table && c.Priv&uint8(want) == uint8(want) {
				return true
			}
		}
		return false
	}

	stmt, err := sqlast.ParseStatement(
		`WITH a AS (INSERT INTO pub WITH b AS (DELETE FROM secret RETURNING *) SELECT * FROM b) SELECT * FROM a`,
	)
	if err != nil {
		t.Fatalf("ParseStatement: %v", err)
	}
	plan := ExtractStatementRBAC(stmt)
	if !plan.WritesInWith {
		t.Fatalf("expected WritesInWith=true, got %+v", plan)
	}
	if !hasCheck(plan, "pub", sqlast.PrivInsert) {
		t.Fatalf("expected INSERT check on pub, got %+v", plan.Checks)
	}
	if !hasCheck(plan, "secret", sqlast.PrivDelete) {
		t.Fatalf("expected DELETE check on secret, got %+v", plan.Checks)
	}

	// Verify depth limit fails closed with Superuser=true.
	deepSQL := "SELECT * FROM c0"
	for i := range maxRBACWithDepth + 1 {
		next := "SELECT * FROM pub"
		if i > 0 {
			next = deepSQL
		}
		deepSQL = "WITH c" + string(rune('a'+i%26)) + " AS (INSERT INTO pub " + next + ") SELECT * FROM c" + string(rune('a'+i%26))
	}
	deepStmt, err := sqlast.ParseStatement(deepSQL)
	if err == nil {
		deepPlan := ExtractStatementRBAC(deepStmt)
		if !deepPlan.Superuser {
			t.Fatalf("expected Superuser=true when nested MutationSQL exceeds depth %d, got %+v", maxRBACWithDepth, deepPlan)
		}
	}
}

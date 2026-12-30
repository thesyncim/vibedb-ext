package rbac

import (
	"fmt"
	"slices"
	"strings"

	"github.com/thesyncim/vibejson"
)

// RoleMeta is the durable catalog JSON representation of one SQL role.
type RoleMeta struct {
	Superuser    bool     `json:"superuser,omitempty"`
	Login        bool     `json:"login,omitempty"`
	CreateDB     bool     `json:"createdb,omitempty"`
	CreateRole   bool     `json:"createrole,omitempty"`
	NoInherit    bool     `json:"no_inherit,omitempty"`
	BypassRLS    bool     `json:"bypassrls,omitempty"`
	Replication  bool     `json:"replication,omitempty"`
	HasConnLimit bool     `json:"-"`
	ConnLimit    int32    `json:"connlimit,omitempty"`
	PasswordHash string   `json:"password_hash,omitempty"`
	ValidUntil   string   `json:"valid_until,omitempty"`
	InRoles      []string `json:"in_roles,omitempty"`
}

// EffectiveConnLimit returns m.ConnLimit, defaulting to -1 (unlimited) when unset.
func (m *RoleMeta) EffectiveConnLimit() int32 {
	if m == nil {
		return -1
	}
	if !m.HasConnLimit && m.ConnLimit == 0 {
		return -1
	}
	return m.ConnLimit
}

// Clone returns a deep copy of m.
func (m *RoleMeta) Clone() *RoleMeta {
	if m == nil {
		return nil
	}
	cp := *m
	cp.InRoles = slices.Clone(m.InRoles)
	return &cp
}

var roleMetaFields = vibejson.MakeFieldSet(
	"superuser",
	"login",
	"createdb",
	"in_roles",
	"createrole",
	"no_inherit",
	"bypassrls",
	"replication",
	"connlimit",
	"password_hash",
	"valid_until",
)

// ValidateCatalogRoleName validates a SQL catalog role name.
func ValidateCatalogRoleName(name string) error {
	if len(name) == 0 || len(name) > MaxObjectNameBytes {
		return ErrInvalidRBACConfig
	}
	if eqFoldASCII(name, "PUBLIC") {
		return ErrInvalidRBACConfig
	}
	return nil
}

// AppendRoleMeta appends the canonical JSON object encoding of meta using vibejson.
func AppendRoleMeta(w vibejson.TrustedAppender, meta *RoleMeta) vibejson.TrustedAppender {
	w = w.RawByteUnchecked('{')
	first := true
	comma := func() {
		if !first {
			w = w.RawByteUnchecked(',')
		}
		first = false
	}
	if meta.Superuser {
		comma()
		w = w.RawUnchecked(`"superuser":true`)
	}
	if meta.Login {
		comma()
		w = w.RawUnchecked(`"login":true`)
	}
	if meta.CreateDB {
		comma()
		w = w.RawUnchecked(`"createdb":true`)
	}
	if meta.CreateRole {
		comma()
		w = w.RawUnchecked(`"createrole":true`)
	}
	if meta.NoInherit {
		comma()
		w = w.RawUnchecked(`"no_inherit":true`)
	}
	if meta.BypassRLS {
		comma()
		w = w.RawUnchecked(`"bypassrls":true`)
	}
	if meta.Replication {
		comma()
		w = w.RawUnchecked(`"replication":true`)
	}
	if meta.HasConnLimit || meta.ConnLimit != 0 {
		comma()
		w = w.RawUnchecked(`"connlimit":`).Int(int64(meta.ConnLimit))
	}
	if meta.PasswordHash != "" {
		comma()
		w = w.RawUnchecked(`"password_hash":`).String(meta.PasswordHash)
	}
	if meta.ValidUntil != "" {
		comma()
		w = w.RawUnchecked(`"valid_until":`).String(meta.ValidUntil)
	}
	if len(meta.InRoles) != 0 {
		comma()
		w = w.RawUnchecked(`"in_roles":[`)
		for i, value := range meta.InRoles {
			if i != 0 {
				w = w.RawByteUnchecked(',')
			}
			w = w.String(value)
		}
		w = w.RawByteUnchecked(']')
	}
	return w.RawByteUnchecked('}')
}

// DecodeRoleMeta decodes a canonical RoleMeta JSON object from c into dst.
func DecodeRoleMeta(c *vibejson.DecodeCursor, dst *RoleMeta) error {
	if err := c.BeginObject("SQL catalog role metadata"); err != nil {
		return err
	}
	var decoded RoleMeta
	var seen uint64
	for first := true; ; first = false {
		name, ok, err := c.NextField(first)
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		index, known := roleMetaFields.Lookup(name, true)
		if !known {
			return fmt.Errorf("%w: unknown role metadata field %q", ErrCorruptRBACState, name)
		}
		bit := uint64(1) << uint(index)
		if seen&bit != 0 {
			return fmt.Errorf("%w: duplicate role metadata field %q", ErrCorruptRBACState, name)
		}
		seen |= bit
		switch index {
		case 0:
			err = c.Bool(&decoded.Superuser)
		case 1:
			err = c.Bool(&decoded.Login)
		case 2:
			err = c.Bool(&decoded.CreateDB)
		case 3:
			err = decodeStringList(c, &decoded.InRoles, MaxCatalogRoles)
		case 4:
			err = c.Bool(&decoded.CreateRole)
		case 5:
			err = c.Bool(&decoded.NoInherit)
		case 6:
			err = c.Bool(&decoded.BypassRLS)
		case 7:
			err = c.Bool(&decoded.Replication)
		case 8:
			var limit int64
			err = c.Int(&limit)
			if err == nil {
				if limit < -1 || limit > (1<<31)-1 {
					return ErrInvalidRBACConfig
				}
				decoded.HasConnLimit = true
				decoded.ConnLimit = int32(limit)
			}
		case 9:
			err = c.String(&decoded.PasswordHash)
			if err == nil {
				decoded.PasswordHash = strings.Clone(decoded.PasswordHash)
			}
		case 10:
			err = c.String(&decoded.ValidUntil)
			if err == nil {
				decoded.ValidUntil = strings.Clone(decoded.ValidUntil)
			}
		}
		if err != nil {
			return err
		}
	}
	*dst = decoded
	return nil
}

func decodeStringList(c *vibejson.DecodeCursor, dst *[]string, limit int) error {
	if err := c.BeginArray("role in_roles"); err != nil {
		return err
	}
	var out []string
	for first := true; ; first = false {
		ok, err := c.NextElement(first)
		if err != nil {
			return err
		}
		if !ok {
			break
		}
		if len(out) >= limit {
			return ErrTooManyRoles
		}
		var s string
		if err := c.String(&s); err != nil {
			return err
		}
		out = append(out, strings.Clone(s))
	}
	*dst = out
	return nil
}

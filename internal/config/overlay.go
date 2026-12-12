package config

import (
	"fmt"
	"strings"
)

// TuberPatch is a field-by-field update of a Tuber: a nil field leaves the
// tuber unchanged, so overlaying a patch built from what the caller actually
// passed is what makes read-modify-persist safe - untouched fields survive
// by construction (socks5 credentials, password_auth, jump and tags
// included). The `portato set` command and the MCP update_tuber tool share
// it.
type TuberPatch struct {
	SSH      *string
	Type     *string
	Local    *string
	Remote   *string
	Identity *string
	Jump     *string

	// Tags, when present, replaces the tuber's tag list; an empty list
	// clears it.
	Tags *[]string

	Enabled *bool

	// PasswordAuth distinguishes "not passed" from "set to inherit": the
	// tuber field is itself a *bool, so the patch needs the Set bit.
	PasswordAuth PassAuthPatch

	Socks5User *string
}

// PassAuthPatch is the patch state of password_auth: Set reports whether
// the caller passed the field at all, Value is the explicit value, and a
// nil Value with Set true means "inherit" (drop the setting).
type PassAuthPatch struct {
	Set   bool
	Value *bool
}

// Apply overlays the set fields of the patch onto t.
func (p TuberPatch) Apply(t *Tuber) {
	if p.SSH != nil {
		t.SSH = *p.SSH
	}
	if p.Type != nil {
		t.Type = *p.Type
	}
	if p.Local != nil {
		t.Local = *p.Local
	}
	if p.Remote != nil {
		t.Remote = *p.Remote
	}
	if p.Identity != nil {
		t.Identity = *p.Identity
	}
	if p.Jump != nil {
		t.Jump = *p.Jump
	}
	if p.Tags != nil {
		t.Tags = *p.Tags
	}
	if p.Enabled != nil {
		t.Enabled = *p.Enabled
	}
	if p.PasswordAuth.Set {
		t.PasswordAuth = p.PasswordAuth.Value
	}
	if p.Socks5User != nil {
		t.Socks5User = *p.Socks5User
	}
}

// ParsePassAuth maps the on/off/inherit tri-state onto the *bool config
// field: "" and "inherit" mean absent (nil), "on"/"true" means true,
// "off"/"false" means false. The CLI --password-auth flag and the MCP
// password_auth argument share it.
func ParsePassAuth(s string) (*bool, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "", "inherit":
		return nil, nil
	case "on", "true":
		v := true
		return &v, nil
	case "off", "false":
		v := false
		return &v, nil
	default:
		return nil, fmt.Errorf("invalid password_auth %q (want on, off or inherit)", s)
	}
}

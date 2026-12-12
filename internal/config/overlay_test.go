package config

import (
	"reflect"
	"testing"
)

func strp(s string) *string { return &s }

func TestTuberPatchApply(t *testing.T) {
	on := true
	off := false
	base := Tuber{
		Name: "db", Type: "local", SSH: "u@h:22", Local: "127.0.0.1:1",
		Remote: "db:5432", Identity: "id_ed25519", Jump: "bastion:22",
		Enabled: true, Tags: []string{"prod"}, Socks5User: "alice",
		Socks5Password: "s3cret",
	}
	authOff := false
	base.PasswordAuth = &authOff

	tags := []string{"db", "nightly"}
	cases := []struct {
		name  string
		patch TuberPatch
		want  func(Tuber) bool
	}{
		{
			name:  "empty patch changes nothing",
			patch: TuberPatch{},
			want:  func(g Tuber) bool { return reflect.DeepEqual(g, base) },
		},
		{
			name:  "set fields, untouched ones survive",
			patch: TuberPatch{SSH: strp("v@h:2222"), Enabled: &off},
			want: func(g Tuber) bool {
				return g.SSH == "v@h:2222" && !g.Enabled &&
					g.Local == base.Local && g.Remote == base.Remote &&
					g.Identity == base.Identity && g.Jump == base.Jump &&
					g.Socks5User == base.Socks5User &&
					g.Socks5Password == base.Socks5Password &&
					g.PasswordAuth != nil && !*g.PasswordAuth
			},
		},
		{
			name:  "tags present replaces the list",
			patch: TuberPatch{Tags: &tags},
			want: func(g Tuber) bool {
				return reflect.DeepEqual(g.Tags, []string{"db", "nightly"})
			},
		},
		{
			name:  "tags present and empty clears the list",
			patch: TuberPatch{Tags: &[]string{}},
			want:  func(g Tuber) bool { return len(g.Tags) == 0 },
		},
		{
			name:  "password auth on",
			patch: TuberPatch{PasswordAuth: PassAuthPatch{Set: true, Value: &on}},
			want: func(g Tuber) bool {
				return g.PasswordAuth != nil && *g.PasswordAuth
			},
		},
		{
			name:  "password auth inherit drops the setting",
			patch: TuberPatch{PasswordAuth: PassAuthPatch{Set: true}},
			want:  func(g Tuber) bool { return g.PasswordAuth == nil },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := base
			tc.patch.Apply(&g)
			if !tc.want(g) {
				t.Fatalf("patched tuber = %+v", g)
			}
		})
	}
}

func TestParsePassAuth(t *testing.T) {
	for _, s := range []string{"", "inherit"} {
		if v, err := ParsePassAuth(s); err != nil || v != nil {
			t.Errorf("ParsePassAuth(%q) = %v, %v; want nil, nil", s, v, err)
		}
	}
	for _, s := range []string{"on", "true", "ON"} {
		v, err := ParsePassAuth(s)
		if err != nil || v == nil || !*v {
			t.Errorf("ParsePassAuth(%q) = %v, %v; want true", s, v, err)
		}
	}
	for _, s := range []string{"off", "false", "OFF"} {
		v, err := ParsePassAuth(s)
		if err != nil || v == nil || *v {
			t.Errorf("ParsePassAuth(%q) = %v, %v; want false", s, v, err)
		}
	}
	if _, err := ParsePassAuth("maybe"); err == nil {
		t.Error("ParsePassAuth(maybe) must fail")
	}
}

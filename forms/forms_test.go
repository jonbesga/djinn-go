package forms

import (
	"errors"
	"net/url"
	"strings"
	"testing"
	"time"

	"djinn/orm"
)

func TestValidation(t *testing.T) {
	loc := time.FixedZone("X", 3600)
	for _, tc := range []struct {
		field *Field
		in    string
		want  any // an error message if it starts with !
	}{
		{Char("f"), " a ", "a"},
		{Char("f"), "  ", "!required"},
		{Char("f", Optional()), "", ""},
		{Char("f", MaxLength(3)), "éééé", "!at most 3"},
		{Char("f", MaxLength(4)), "éééé", "éééé"},
		{Char("f"), "a\x00", "!not allowed"},
		{Password("f"), " a ", " a "},
		{Integer("f"), "-12", int64(-12)},
		{Integer("f"), "1.5", "!whole number"},
		{Integer("f", Optional()), "", nil},
		{Float("f"), "1.5", 1.5},
		{Float("f"), "NaN", "!a number"},
		{Boolean("f"), "on", true},
		{Boolean("f"), "", false},
		{Boolean("f", Label("Agree"), func(f *Field) { f.Required = true }), "", "!required"},
		{Email("f"), "a@b.co", "a@b.co"},
		{Email("f"), "A <a@b.co>", "!valid email"},
		{Email("f"), "a@b", "!valid email"},
		{URL("f"), "https://x.co/a", "https://x.co/a"},
		{URL("f"), "javascript:alert(1)", "!valid URL"},
		{Slug("f"), "a-b_1", "a-b_1"},
		{Slug("f"), "a b", "!only letters"},
		{Date("f"), "2026-02-28", orm.NewDate(2026, 2, 28)},
		{Date("f"), "2026-02-30", "!valid date"},
		{DateTime("f", loc), "2026-01-01T00:30", time.Date(2025, 12, 31, 23, 30, 0, 0, time.UTC)},
		{Select("f", []orm.Choice{{Value: "a", Label: "A"}}), "a", "a"},
		{Select("f", []orm.Choice{{Value: "a", Label: "A"}}), "b", "!available choices"},
		{Char("f", Validate(func(v any) error { return errors.New("custom") })), "a", "!custom"},
	} {
		f := New(tc.field).Bind(url.Values{"f": {tc.in}})
		valid := f.IsValid()
		if msg, isErr := tc.want.(string); isErr && strings.HasPrefix(msg, "!") {
			if valid || !strings.Contains(strings.Join(f.Errors()["f"], ""), msg[1:]) {
				t.Errorf("%q: errors %v, want %q", tc.in, f.Errors(), msg[1:])
			}
		} else if !valid || f.Cleaned["f"] != tc.want {
			t.Errorf("%q: got %#v %v, want %#v", tc.in, f.Cleaned["f"], f.Errors(), tc.want)
		}
	}
}

func TestRendering(t *testing.T) {
	f := New(Char("name", Help("<help>"), MaxLength(5)), Textarea("bio"), Password("pw"), Boolean("ok"),
		Select("s", []orm.Choice{{Value: "1", Label: "<One>"}, {Value: "2", Label: "Two"}}))
	if f.IsValid() {
		t.Error("an unbound form is not valid")
	}
	f.Clean = func(f *Form) error { return errors.New("never reached") }
	f.Bind(url.Values{"name": {`"><script>`}, "bio": {"</textarea>"}, "pw": {"hunter2"}, "ok": {"on"}, "s": {"2"}})
	f.IsValid()
	html := string(f.HTML())
	for _, want := range []string{"&#34;&gt;&lt;script&gt;", "&lt;/textarea&gt;", "&lt;help&gt;", "&lt;One&gt;",
		`<option value="2" selected>`, " checked", `aria-invalid="true"`, `aria-describedby="id_name_help id_name_errors"`} {
		if !strings.Contains(html, want) {
			t.Errorf("missing %q in %s", want, html)
		}
	}
	for _, bad := range []string{"<script>", "hunter2", "never reached"} {
		if strings.Contains(html, bad) {
			t.Errorf("found %q", bad)
		}
	}
}

func TestCrossFieldErrors(t *testing.T) {
	f := New(Char("a"), Char("b"))
	f.Clean = func(f *Form) error {
		if f.Text("a") != f.Text("b") {
			f.AddError("b", "Must match.")
			return errors.New("Form-wide.")
		}
		return nil
	}
	if f.Bind(url.Values{"a": {"1"}, "b": {"2"}}).IsValid() || len(f.Errors()["b"]) != 1 || f.NonFieldErrors()[0] != "Form-wide." {
		t.Errorf("%v", f.Errors())
	}
	if !f.Bind(url.Values{"a": {"1"}, "b": {"1"}}).IsValid() {
		t.Error("rebinding should start over")
	}
}

package templates

import (
	"errors"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"
)

type person struct {
	FirstName string
	Friends   []*person
	secret    string
}

func (p *person) Greeting() string        { return "hi " + p.FirstName }
func (p *person) Broken() (string, error) { return "", errors.New("kaput") }
func (p *person) Rename(string)           {}

type day struct{ t time.Time }

func (d day) DateOnly() time.Time { return d.t }

func render(t *testing.T, src string, vars Vars) string {
	t.Helper()
	e := New()
	tpl, err := e.Parse("t.html", src)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	out, err := tpl.Render(vars)
	if err != nil {
		t.Fatalf("%s: %v", src, err)
	}
	return out
}

func TestRender(t *testing.T) {
	ada := &person{FirstName: "Ada", Friends: []*person{{FirstName: "Bob"}, {FirstName: "Cy"}}}
	when := time.Date(2026, 9, 3, 15, 4, 0, 0, time.UTC)
	vars := Vars{"p": ada, "x": "<b>&'\"", "n": 3, "zero": 0, "f": 3.14159, "list": []int{1, 2, 3}, "none": nil,
		"m": map[string]any{"b": 2, "a": 1}, "ok": true, "when": when, "day": day{when}, "fn": func() string { return "called" },
		"big": 1234567, "s": "hello big world", "html": Safe("<i>")}
	for _, tc := range [][2]string{
		{"{{ x }}", "&lt;b&gt;&amp;&#39;&#34;"},
		{"{{ x|safe }}{{ html }}", "<b>&'\"<i>"},
		{"{% autoescape off %}{{ x }}{% endautoescape %}{{ x }}", "<b>&'\"&lt;b&gt;&amp;&#39;&#34;"},
		{"{{ html|upper }}", "&lt;I&gt;"}, // changing safe text loses the promise
		{"{{ p.first_name }} {{ p.FirstName }} {{ p.greeting }} {{ p.friends.1.first_name }}", "Ada Ada hi Ada Cy"},
		{"[{{ p.secret }}{{ p.nope }}{{ nope.a.b }}{{ none }}]", "[]"},
		{"{{ m.a }}{{ fn }}{{ ok }}{{ f }}", "1calledTrue3.14159"},
		{"{# gone #}{% comment %}{{ bad bad }}{% endcomment %}ok", "ok"},
		{"{% verbatim %}{{ x }}{% if %}{% endverbatim %}", "{{ x }}{% if %}"},
		{"{% if zero %}a{% elif n > 2 and not none %}b{% else %}c{% endif %}", "b"},
		{"{% if n == 3 or nope.x %}y{% endif %}{% if 'big' in s %}y{% endif %}{% if 5 not in list %}y{% endif %}{% if none is None %}y{% endif %}", "yyyy"},
		{"{% if list|length >= 3 %}y{% endif %}{% if not zero and n != 4 %}y{% endif %}{% if s < 3 %}n{% endif %}", "yy"},
		{"{% for i in list %}{{ forloop.counter }}{{ i }}{% if not forloop.last %},{% endif %}{% endfor %}", "11,22,33"},
		{"{% for k, v in m %}{{ k }}{{ v }}{% endfor %}{% for i in none %}x{% empty %}-{% endfor %}{% for i in list reversed %}{{ i }}{% endfor %}", "a1b2-321"},
		{"{% for i in list %}{% for j in list %}{{ forloop.parentloop.counter }}{% endfor %}{% endfor %}", "111222333"},
		{"{% for i in list %}{% cycle 'a' 'b' %}{% endfor %}{% firstof zero nope 'z' %}", "abaz"},
		{"{% with a=n b='q' %}{{ a }}{{ b }}{% endwith %}{{ a }}", "3q"},
		{"{% now 'Y' as year %}{% if year > '2000' %}y{% endif %}", "y"},
		{"{{ when }}|{{ when|date:'D d M Y H:i jS' }}|{{ when|date:'\\Y Y' }}|{{ day }}", "Sept. 3, 2026, 3:04 p.m.|Thu 03 Sep 2026 15:04 3rd|Y 2026|Sept. 3, 2026"},
		{"{{ nope|default:'d' }}{{ zero|default_if_none:'d' }}{{ ok|yesno:'on,off' }}", "d0on"},
		{"{{ s|truncatewords:2 }}|{{ s|truncatechars:7 }}|{{ s|title }}|{{ s|capfirst }}|{{ s|slugify }}", "hello big …|hello…|Hello Big World|Hello big world|hello-big-world"},
		{"vote{{ n|pluralize }} vote{{ 1|pluralize }} cherr{{ n|pluralize:'y,ies' }}", "votes vote cherries"},
		{"{{ list|join:', ' }}|{{ list|first }}{{ list|last }}|{{ s|cut:' ' }}", "1, 2, 3|13|hellobigworld"},
		{"{{ f|floatformat:2 }}|{{ 3.0|floatformat }}|{{ big|intcomma }}|{{ n|add:2 }}|{{ n|divisibleby:3 }}|{{ 2048|filesizeformat }}", "3.14|3|1,234,567|5|True|2.0 KB"},
		{"{{ 'a|b:c'|upper }}", "A|B:C"},
		{"{{ x|linebreaksbr }}", "&lt;b&gt;&amp;&#39;&#34;"},
		{"{{ x|json_script:'d' }}", `<script id="d" type="application/json">"\u003cb\u003e\u0026'\""</script>`},
	} {
		if got := render(t, tc[0], vars); got != tc[1] {
			t.Errorf("%s\n got %q\nwant %q", tc[0], got, tc[1])
		}
	}
	if len(vars) != 15 {
		t.Error("rendering changed the caller's variables")
	}
}

func TestInheritance(t *testing.T) {
	files := fstest.MapFS{}
	for name, src := range map[string]string{
		"base.html":  "<{% block title %}base{% endblock %}|{% block body %}{% block inner %}in{% endblock %}{% endblock %}>",
		"mid.html":   `{% extends "base.html" %}{% block title %}mid-{{ block.super }}{% endblock %}`,
		"leaf.html":  `{% extends "mid.html" %}{% block title %}leaf-{{ block.super }}{% endblock %}{% block inner %}{{ v }}{% include "part.html" with w=v only %}{% endblock %}ignored`,
		"part.html":  "({{ w }}{{ v }}{% block title %}own{% endblock %})",
		"loop.html":  `{% extends "loop.html" %}`,
		"loop2.html": `{% include "loop2.html" %}`,
	} {
		files[name] = &fstest.MapFile{Data: []byte(src)}
	}
	e := New(fstest.MapFS{"mid.html": files["mid.html"]}, files)
	var wg sync.WaitGroup
	for range 8 { // cached templates are shared between requests
		wg.Go(func() {
			got, err := e.Render("leaf.html", Vars{"v": "<"})
			if want := "<leaf-mid-base|&lt;(&lt;own)>"; err != nil || got != want {
				t.Errorf("got %q, %v; want %q", got, err, want)
			}
		})
	}
	wg.Wait()
	for _, name := range []string{"loop.html", "loop2.html", "missing.html", "../etc/passwd"} {
		if _, err := e.Render(name, nil); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func TestErrors(t *testing.T) {
	for src, want := range map[string]string{
		"a\nb{% if x %}":               "t.html:2",
		"{% nope %}":                   `unknown tag "nope"`,
		"{{ x|nope }}":                 `unknown filter "nope"`,
		"{% endif %}":                  `unknown tag "endif"`,
		"{% for x of y %}{% endfor %}": "usage",
		"{{ a b }}":                    "cannot parse",
		"{{ x._private }}":             "underscore",
		"{% if a == %}{% endif %}":     "incomplete",
		"x{% extends 'a' %}":           "must come first",
		"{% block a %}{% endblock %}{% block a %}{% endblock %}": "twice",
		"{% if a %}{% else %}{% elif b %}{% endif %}":            "unknown tag",
	} {
		if _, err := New().Parse("t.html", src); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: want %q, got %v", src, want, err)
		}
	}
	tpl, _ := New().Parse("t.html", "\n{{ p.broken }}")
	if _, err := tpl.Render(Vars{"p": &person{}}); err == nil || !strings.Contains(err.Error(), "t.html:2: p.broken: kaput") {
		t.Error(err)
	}
}

func TestTimeSince(t *testing.T) {
	now := time.Now()
	for d, want := range map[time.Duration]string{
		time.Second: "0 minutes", 61 * time.Minute: "1 hour, 1 minute", 50 * time.Hour: "2 days, 2 hours",
		24*time.Hour + time.Minute: "1 day", 400 * 24 * time.Hour: "1 year, 1 month",
	} {
		if got := TimeSince(now.Add(-d), now); got != want {
			t.Errorf("%v: %q want %q", d, got, want)
		}
	}
}

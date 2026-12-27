package templates

import (
	"encoding/json"
	"fmt"
	"html"
	"math"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func text(f func(string) string) FilterFunc {
	return func(v, _ any) (any, error) { return f(toString(v)), nil }
}

func number(arg any) (int, error) {
	if f, ok := toFloat(arg); ok {
		return int(f), nil
	}
	n, err := strconv.Atoi(toString(arg))
	if err != nil {
		return 0, fmt.Errorf("needs a number, got %q", toString(arg))
	}
	return n, nil
}

// escaped is v as HTML: unchanged if it is already safe.
func escaped(v any) string {
	if s, ok := v.(Safe); ok {
		return string(s)
	}
	return html.EscapeString(toString(v))
}

var (
	notSlug    = regexp.MustCompile(`[^a-z0-9_\s-]+`)
	slugSpaces = regexp.MustCompile(`[-\s]+`)
	paragraphs = regexp.MustCompile(`\n{2,}`)
)

// Slugify makes a string usable in a URL.
func Slugify(s string) string {
	s = notSlug.ReplaceAllString(strings.ToLower(s), "")
	return strings.Trim(slugSpaces.ReplaceAllString(s, "-"), "-_")
}

func capfirst(s string) string {
	r, n := utf8.DecodeRuneInString(s)
	if n == 0 {
		return s
	}
	return string(unicode.ToUpper(r)) + s[n:]
}

// dateOnly is a calendar day, which is the same in every time zone.
type dateOnly interface{ DateOnly() time.Time }

func inLocation(v any, loc *time.Location) any {
	switch t := v.(type) {
	case time.Time:
		return t.In(loc)
	case *time.Time:
		if t != nil {
			return t.In(loc)
		}
		return nil
	}
	return v
}

func dateFilter(def string) FilterFunc {
	return func(v, arg any) (any, error) {
		if d, ok := v.(dateOnly); ok {
			v = d.DateOnly()
		}
		t, ok := v.(time.Time)
		if !ok {
			return "", nil
		}
		if arg != nil {
			return FormatDate(t, toString(arg)), nil
		}
		return FormatDate(t, def), nil
	}
}

func commas(s string) string {
	sign := ""
	if strings.HasPrefix(s, "-") {
		sign, s = "-", s[1:]
	}
	whole, frac, hasFrac := strings.Cut(s, ".")
	for i := len(whole) - 3; i > 0; i -= 3 {
		whole = whole[:i] + "," + whole[i:]
	}
	if hasFrac {
		whole += "." + frac
	}
	return sign + whole
}

// TimeSince describes the time between two moments: "2 days, 3 hours".
func TimeSince(from, to time.Time) string {
	d := to.Sub(from)
	if d < time.Minute {
		return "0 minutes"
	}
	const day = 24 * time.Hour
	units := []struct {
		name string
		size time.Duration
	}{{"year", 365 * day}, {"month", 30 * day}, {"week", 7 * day}, {"day", day}, {"hour", time.Hour}, {"minute", time.Minute}}
	var parts []string
	for _, u := range units {
		n := int(d / u.size)
		if n == 0 {
			if len(parts) > 0 {
				break // only adjacent units
			}
			continue
		}
		d -= time.Duration(n) * u.size
		s := fmt.Sprintf("%d %s", n, u.name)
		if n > 1 {
			s += "s"
		}
		if parts = append(parts, s); len(parts) == 2 {
			break
		}
	}
	return strings.Join(parts, ", ")
}

func since(flip bool) FilterFunc {
	return func(v, arg any) (any, error) {
		if p, ok := v.(*time.Time); ok && p != nil {
			v = *p
		}
		from, ok := v.(time.Time)
		if !ok {
			return "", nil
		}
		to, ok := arg.(time.Time)
		if !ok {
			to = time.Now()
		}
		if flip {
			from, to = to, from
		}
		return TimeSince(from, to), nil
	}
}

var builtinFilters map[string]FilterFunc

func init() {
	builtinFilters = map[string]FilterFunc{
		"upper":    text(strings.ToUpper),
		"lower":    text(strings.ToLower),
		"capfirst": text(capfirst),
		"slugify":  text(Slugify),
		"title": text(func(s string) string {
			prev := ' '
			return strings.Map(func(r rune) rune {
				defer func() { prev = r }()
				if unicode.IsLetter(prev) || prev == '\'' {
					return unicode.ToLower(r)
				}
				return unicode.ToUpper(r)
			}, s)
		}),
		"urlencode": text(url.QueryEscape),
		"wordcount": func(v, _ any) (any, error) { return len(strings.Fields(toString(v))), nil },
		"cut": func(v, arg any) (any, error) {
			return strings.ReplaceAll(toString(v), toString(arg), ""), nil
		},
		"safe":   func(v, _ any) (any, error) { return Safe(toString(v)), nil },
		"escape": func(v, _ any) (any, error) { return Safe(escaped(v)), nil },

		"default": func(v, arg any) (any, error) {
			if Truthy(v) {
				return v, nil
			}
			return arg, nil
		},
		"default_if_none": func(v, arg any) (any, error) {
			if v == nil {
				return arg, nil
			}
			return v, nil
		},
		"yesno": func(v, arg any) (any, error) {
			words := []string{"yes", "no", "maybe"}
			if arg != nil {
				words = strings.Split(toString(arg), ",")
			}
			if len(words) < 2 {
				return v, nil
			}
			switch {
			case v == nil && len(words) > 2:
				return words[2], nil
			case Truthy(v):
				return words[0], nil
			}
			return words[1], nil
		},
		"pluralize": func(v, arg any) (any, error) {
			one, many := "", "s"
			if arg != nil {
				var ok bool
				if one, many, ok = strings.Cut(toString(arg), ","); !ok {
					one, many = "", one
				}
			}
			n, ok := toFloat(v)
			if !ok {
				items, err := toSlice(v)
				if err != nil {
					return "", nil
				}
				n = float64(len(items))
			}
			if n == 1 {
				return one, nil
			}
			return many, nil
		},

		"length": func(v, _ any) (any, error) {
			items, err := toSlice(v)
			if err != nil {
				return 0, nil
			}
			return len(items), nil
		},
		"first": func(v, _ any) (any, error) {
			if items, err := toSlice(v); err == nil && len(items) > 0 {
				return items[0], nil
			}
			return "", nil
		},
		"last": func(v, _ any) (any, error) {
			if items, err := toSlice(v); err == nil && len(items) > 0 {
				return items[len(items)-1], nil
			}
			return "", nil
		},
		"join": func(v, arg any) (any, error) {
			items, err := toSlice(v)
			if err != nil {
				return nil, err
			}
			parts := make([]string, len(items))
			for i, x := range items {
				parts[i] = escaped(x)
			}
			return Safe(strings.Join(parts, escaped(arg))), nil
		},

		"truncatechars": func(v, arg any) (any, error) {
			n, err := number(arg)
			if r := []rune(toString(v)); err == nil && len(r) > n && n > 0 {
				return strings.TrimRight(string(r[:n-1]), " ") + "…", nil
			}
			return v, err
		},
		"truncatewords": func(v, arg any) (any, error) {
			n, err := number(arg)
			if words := strings.Fields(toString(v)); err == nil && len(words) > n && n > 0 {
				return strings.Join(words[:n], " ") + " …", nil
			}
			return v, err
		},
		"linebreaks": func(v, _ any) (any, error) {
			s := strings.TrimSpace(strings.ReplaceAll(escaped(v), "\r\n", "\n"))
			if s == "" {
				return Safe(""), nil
			}
			parts := paragraphs.Split(s, -1)
			for i, p := range parts {
				parts[i] = "<p>" + strings.ReplaceAll(p, "\n", "<br>") + "</p>"
			}
			return Safe(strings.Join(parts, "\n")), nil
		},
		"linebreaksbr": func(v, _ any) (any, error) {
			return Safe(strings.ReplaceAll(strings.ReplaceAll(escaped(v), "\r\n", "\n"), "\n", "<br>")), nil
		},

		"add": func(v, arg any) (any, error) {
			a, okA := toFloat(v)
			b, okB := toFloat(arg)
			if okA && okB {
				if sum := a + b; sum == math.Trunc(sum) && math.Abs(sum) < 1<<53 {
					return int64(sum), nil
				}
				return a + b, nil
			}
			return toString(v) + toString(arg), nil
		},
		"divisibleby": func(v, arg any) (any, error) {
			a, err := number(v)
			if err != nil {
				return false, err
			}
			b, err := number(arg)
			return err == nil && b != 0 && a%b == 0, err
		},
		"floatformat": func(v, arg any) (any, error) {
			f, ok := toFloat(v)
			if !ok {
				var err error
				if f, err = strconv.ParseFloat(toString(v), 64); err != nil {
					return "", nil
				}
			}
			places := -1
			if arg != nil {
				var err error
				if places, err = number(arg); err != nil {
					return nil, err
				}
			}
			if places < 0 { // show decimals only when there are some
				if f == math.Trunc(f) {
					return strconv.FormatFloat(f, 'f', 0, 64), nil
				}
				places = -places
			}
			return strconv.FormatFloat(f, 'f', places, 64), nil
		},
		"intcomma": func(v, _ any) (any, error) {
			if _, ok := toFloat(v); !ok {
				return v, nil
			}
			return commas(toString(v)), nil
		},
		"filesizeformat": func(v, _ any) (any, error) {
			f, ok := toFloat(v)
			if !ok || f < 0 {
				return "0 bytes", nil
			}
			if f < 1024 {
				if f == 1 {
					return "1 byte", nil
				}
				return fmt.Sprintf("%.0f bytes", f), nil
			}
			for _, unit := range []string{"KB", "MB", "GB", "TB"} {
				if f /= 1024; f < 1024 || unit == "TB" {
					return fmt.Sprintf("%.1f %s", f, unit), nil
				}
			}
			return "", nil
		},

		"date":      dateFilter("N j, Y"),
		"time":      dateFilter("P"),
		"timesince": since(false),
		"timeuntil": since(true),

		"json_script": func(v, arg any) (any, error) {
			b, err := json.Marshal(v) // escapes <, > and &
			id := ""
			if arg != nil {
				id = ` id="` + html.EscapeString(toString(arg)) + `"`
			}
			return Safe(`<script` + id + ` type="application/json">` + string(b) + `</script>`), err
		},
	}
}

var apMonths = [...]string{"Jan.", "Feb.", "March", "April", "May", "June", "July", "Aug.", "Sept.", "Oct.", "Nov.", "Dec."}

// FormatDate formats a time with Django's (PHP-style) format characters. A
// backslash makes the next character literal.
func FormatDate(t time.Time, format string) string {
	var b strings.Builder
	escape := false
	for _, ch := range format {
		if escape {
			b.WriteRune(ch)
			escape = false
			continue
		}
		layout := ""
		switch ch {
		case '\\':
			escape = true
		case 'd':
			layout = "02"
		case 'j':
			layout = "2"
		case 'D':
			layout = "Mon"
		case 'l':
			layout = "Monday"
		case 'm':
			layout = "01"
		case 'n':
			layout = "1"
		case 'M':
			layout = "Jan"
		case 'F':
			layout = "January"
		case 'y':
			layout = "06"
		case 'Y':
			layout = "2006"
		case 'H':
			layout = "15"
		case 'h':
			layout = "03"
		case 'g':
			layout = "3"
		case 'i':
			layout = "04"
		case 's':
			layout = "05"
		case 'A':
			layout = "PM"
		case 'T', 'e':
			layout = "MST"
		case 'O':
			layout = "-0700"
		case 'c':
			layout = time.RFC3339
		case 'r':
			layout = time.RFC1123Z
		case 'b':
			b.WriteString(strings.ToLower(t.Format("Jan")))
		case 'N':
			b.WriteString(apMonths[t.Month()-1])
		case 'G':
			b.WriteString(strconv.Itoa(t.Hour()))
		case 'w':
			b.WriteString(strconv.Itoa(int(t.Weekday())))
		case 'z':
			b.WriteString(strconv.Itoa(t.YearDay()))
		case 't':
			b.WriteString(strconv.Itoa(time.Date(t.Year(), t.Month()+1, 0, 0, 0, 0, 0, time.UTC).Day()))
		case 'U':
			b.WriteString(strconv.FormatInt(t.Unix(), 10))
		case 'a':
			b.WriteString(meridiem(t))
		case 'S':
			suffix := "th"
			if d := t.Day(); d/10 != 1 {
				switch d % 10 {
				case 1:
					suffix = "st"
				case 2:
					suffix = "nd"
				case 3:
					suffix = "rd"
				}
			}
			b.WriteString(suffix)
		case 'P':
			switch {
			case t.Hour() == 0 && t.Minute() == 0:
				b.WriteString("midnight")
			case t.Hour() == 12 && t.Minute() == 0:
				b.WriteString("noon")
			case t.Minute() == 0:
				b.WriteString(t.Format("3 ") + meridiem(t))
			default:
				b.WriteString(t.Format("3:04 ") + meridiem(t))
			}
		default:
			b.WriteRune(ch)
		}
		if layout != "" {
			b.WriteString(t.Format(layout))
		}
	}
	return b.String()
}

func meridiem(t time.Time) string {
	if t.Hour() < 12 {
		return "a.m."
	}
	return "p.m."
}

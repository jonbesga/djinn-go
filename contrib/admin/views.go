package admin

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"djinn"
	"djinn/contrib/auth"
	"djinn/contrib/messages"
	"djinn/forms"
	"djinn/orm"
	"djinn/templates"
	"djinn/web"
)

type column struct {
	Label string
	URL   string // sorts by this column; empty if it cannot
	Sort  string // "ascending" or "descending" if sorted by it
}

type pair struct{ Label, Text string }

type row struct {
	URL   string
	Cells []any
}

type option struct {
	Label, URL string
	Active     bool
}

type filter struct {
	Label   string
	Options []option
}

// with returns the list's address with some query parameters changed. Any
// change goes back to the first page.
func with(r *djinn.Request, pairs ...string) string {
	q := r.URL.Query()
	q.Del("p")
	for i := 0; i < len(pairs); i += 2 {
		if pairs[i+1] == "" {
			q.Del(pairs[i])
		} else {
			q.Set(pairs[i], pairs[i+1])
		}
	}
	return "?" + q.Encode()
}

func (s *Site) list(r *djinn.Request, g *registration, meta *orm.Meta) (*djinn.Response, error) {
	q := orm.NewQuery(r.DB, meta)
	display := g.ListDisplay

	// Search: every word must appear in at least one of the fields.
	search := strings.TrimSpace(r.GET("q"))
	if len(g.SearchFields) > 0 {
		for word := range strings.FieldsSeq(search) {
			var any []orm.Cond
			for _, f := range g.SearchFields {
				any = append(any, orm.Q{f + "__icontains": word})
			}
			q = q.Filter(orm.Or(any...))
		}
	}

	var filters []filter
	for _, name := range g.ListFilter {
		f := meta.Field(name)
		if f == nil {
			return nil, fmt.Errorf("admin: ListFilter: %s has no field %q", meta.Name, name)
		}
		choices, err := filterChoices(r, f)
		if err != nil {
			return nil, err
		}
		current := r.GET(name)
		out := filter{Label: capital(f.Verbose), Options: []option{{"All", with(r, name, ""), true}}}
		for _, c := range choices {
			active := current != "" && c.Value == current
			if active {
				q = q.Filter(orm.Q{name: c.Value})
				out.Options[0].Active = false
			}
			out.Options = append(out.Options, option{c.Label, with(r, name, c.Value), active})
		}
		filters = append(filters, out)
	}

	order := r.GET("o")
	sortable := func(name string) bool { f := meta.Field(name); return f != nil && f.Kind != orm.JSONField }
	if sortable(strings.TrimPrefix(order, "-")) {
		q = q.OrderBy(order, "-id")
	} else if order = ""; len(g.Ordering) > 0 {
		q = q.OrderBy(g.Ordering...)
	} else if len(meta.Ordering) == 0 {
		q = q.OrderBy("-id")
	}

	total, err := q.Count(r.Ctx())
	if err != nil {
		return nil, err
	}
	page := Paginate(total, g.PageSize, r.GET("p"))

	var columns []column
	if len(display) == 0 {
		columns = []column{{Label: capital(meta.VerboseName)}}
	}
	for _, name := range display {
		f := meta.Field(name)
		if f == nil {
			columns = append(columns, column{Label: capital(strings.ReplaceAll(name, "_", " "))})
			continue
		}
		if f.Kind == orm.ForeignKeyField {
			q = q.SelectRelated(name)
		}
		c := column{Label: capital(f.Verbose)}
		if sortable(name) {
			c.URL = with(r, "o", name)
			switch order {
			case name:
				c.Sort, c.URL = "ascending", with(r, "o", "-"+name)
			case "-" + name:
				c.Sort = "descending"
			}
		}
		columns = append(columns, c)
	}

	objs, err := q.Limit(g.PageSize).Offset(page.Offset).All(r.Ctx())
	if err != nil {
		return nil, err
	}
	rows := make([]row, len(objs))
	for i, obj := range objs {
		rows[i].URL = path(r, "change", meta, obj.(orm.Record).PK())
		if len(display) == 0 {
			rows[i].Cells = []any{orm.Str(obj)}
		}
		for _, name := range display {
			v, err := cell(obj, meta, name)
			if err != nil {
				return nil, err
			}
			rows[i].Cells = append(rows[i].Cells, v)
		}
	}

	vars := djinn.Vars{"title": capital(meta.VerboseNamePlural), "columns": columns, "rows": rows, "filters": filters,
		"total": total, "page": page, "search": search, "searchable": len(g.SearchFields) > 0}
	keep := url.Values{}
	for k, v := range r.URL.Query() {
		if k != "q" && k != "p" {
			keep[k] = v
		}
	}
	vars["keep"] = keep // hidden inputs, so that searching keeps the filters
	filtered := r.URL.Query()
	filtered.Del("p")
	filtered.Del("o")
	vars["filtered"] = len(filtered) > 0
	link := func(n int) string {
		q := r.URL.Query()
		q.Set("p", strconv.Itoa(n))
		return "?" + q.Encode()
	}
	if page.Number > 1 {
		vars["previous_url"] = link(page.Number - 1)
	}
	if page.Number < page.Pages {
		vars["next_url"] = link(page.Number + 1)
	}
	if g.can(auth.CurrentUser(r), Add) {
		vars["add_url"] = path(r, "add", meta)
	}
	return s.render(r, "list.html", meta, vars)
}

func filterChoices(r *djinn.Request, f *orm.Field) ([]orm.Choice, error) {
	switch {
	case len(f.Choices) > 0:
		return f.Choices, nil
	case f.Kind == orm.BooleanField:
		return []orm.Choice{{Value: "true", Label: "Yes"}, {Value: "false", Label: "No"}}, nil
	case f.Kind == orm.ForeignKeyField:
		rel, err := f.Related()
		if err != nil {
			return nil, err
		}
		objs, err := orm.NewQuery(r.DB, rel).Limit(50).All(r.Ctx())
		if err != nil {
			return nil, err
		}
		out := make([]orm.Choice, len(objs))
		for i, o := range objs {
			out[i] = orm.Choice{Value: strconv.FormatInt(o.(orm.Record).PK(), 10), Label: orm.Str(o)}
		}
		return out, nil
	}
	return nil, fmt.Errorf("admin: ListFilter does not support field %q", f.Name)
}

// cell is the value of a list column, ready for the template.
func cell(obj any, meta *orm.Meta, name string) (any, error) {
	if f := meta.Field(name); f != nil {
		v := f.Value(obj)
		for _, c := range f.Choices {
			if c.Value == fmt.Sprint(v) {
				return c.Label, nil
			}
		}
		if b, ok := v.(bool); ok {
			if b {
				return templates.Safe(`<span class="yes">Yes</span>`), nil
			}
			return templates.Safe(`<span class="no">No</span>`), nil
		}
		if f.Kind == orm.TextField || f.Kind == orm.CharField {
			if s := []rune(fmt.Sprint(v)); len(s) > 100 {
				return string(s[:99]) + "…", nil
			}
		}
		if f.Null && (!templates.Truthy(v) || (f.Kind == orm.ForeignKeyField && f.RelatedID(obj) == 0)) {
			return "–", nil
		}
		return v, nil
	}
	v, err := templates.Lookup(obj, name)
	if err == nil && v == nil {
		err = fmt.Errorf("%s has no field or method %q", meta.Name, name)
	}
	if err != nil {
		return nil, fmt.Errorf("admin: ListDisplay: %w", err)
	}
	return v, nil
}

// Page is one page of a longer list.
type Page struct{ Number, Pages, Offset int }

// Paginate works out a page from its number in the URL, clamped to the pages
// that exist.
func Paginate(total, size int, number string) Page {
	pages := max(1, (total+size-1)/size)
	n, _ := strconv.Atoi(number)
	n = min(max(n, 1), pages)
	return Page{n, pages, (n - 1) * size}
}

func (s *Site) edit(r *djinn.Request, g *registration, meta *orm.Meta) (*djinn.Response, error) {
	ctx, user := r.Ctx(), auth.CurrentUser(r)
	adding := r.Param("id") == ""
	action, obj := Change, meta.New()
	if adding {
		action = Add
	} else {
		var err error
		if obj, err = web.Get404(s.object(r, meta)); err != nil {
			return nil, err
		}
	}
	editable := g.can(user, action)
	if r.Method != "GET" && r.Method != "HEAD" && !editable {
		return nil, djinn.Forbidden("You do not have permission to do this.")
	}
	title := orm.Str(obj) // before the form changes it
	opts := forms.ModelOptions{Fields: g.Fields, Exclude: g.Exclude, Location: r.Env.Settings.TimeZone}
	if g.Extra != nil {
		opts.Extra = g.Extra(obj)
	}
	form, err := forms.ForModel(ctx, r.DB, obj, opts)
	if err != nil {
		return nil, err
	}

	status := 200
	if r.Method == "POST" {
		ok, err := form.Bind(r.POST()).IsValid(ctx)
		if err != nil {
			return nil, err
		}
		if ok && g.BeforeSave != nil {
			if err := g.BeforeSave(r, obj, form); err != nil {
				return nil, err
			}
			ok = len(form.Errors()) == 0
		}
		if ok {
			err := r.DB.Atomic(ctx, func(tx *orm.DB) error {
				if err := tx.Save(ctx, obj); err != nil {
					return err
				}
				return record(ctx, tx, user, action, meta, obj.(orm.Record).PK(), orm.Str(obj))
			})
			switch {
			case orm.IsUniqueViolation(err): // someone else got there first
				form.AddError("", "Another "+meta.VerboseName+" with these values was just saved.")
			case err != nil:
				return nil, err
			default:
				verb := map[Action]string{Add: "added", Change: "saved"}[action]
				messages.Success(r, fmt.Sprintf("The %s “%s” was %s.", meta.VerboseName, orm.Str(obj), verb))
				switch {
				case r.POST().Has("_continue"):
					return djinn.RedirectTo(path(r, "change", meta, obj.(orm.Record).PK())), nil
				case r.POST().Has("_another") && g.can(user, Add):
					return djinn.RedirectTo(path(r, "add", meta)), nil
				}
				return djinn.RedirectTo(path(r, "list", meta)), nil
			}
		}
		status = 422
	}

	vars := djinn.Vars{"form": form.Form, "title": title, "adding": adding, "editable": editable}
	if adding {
		vars["title"] = "Add " + meta.VerboseName
	}
	if !editable {
		var values []pair
		for _, f := range meta.Fields {
			// Whatever is kept out of the form is kept out of here too.
			if slices.Contains(g.Exclude, f.Name) || f.Kind == orm.BinaryField || form.Field(f.Name) == nil || form.Field(f.Name).Widget == "password" {
				continue
			}
			b := form.Field(f.Name)
			text := b.Value()
			for _, c := range b.Choices {
				if c.Value == text {
					text = c.Label
				}
			}
			values = append(values, pair{b.Label, text})
		}
		vars["values"] = values
	}
	if !adding && g.can(user, Delete) {
		vars["delete_url"] = path(r, "delete", meta, r.ParamInt("id"))
	}
	if g.can(user, Add) {
		vars["add_url"] = path(r, "add", meta)
	}
	res, err := s.render(r, "edit.html", meta, vars)
	if err != nil {
		return nil, err
	}
	return res.WithStatus(status), nil
}

func (s *Site) delete(r *djinn.Request, g *registration, meta *orm.Meta) (*djinn.Response, error) {
	ctx := r.Ctx()
	obj, err := web.Get404(s.object(r, meta))
	if err != nil {
		return nil, err
	}
	id, name := obj.(orm.Record).PK(), orm.Str(obj)
	if r.Method == "POST" {
		err := r.DB.Atomic(ctx, func(tx *orm.DB) error {
			if err := tx.Delete(ctx, obj); err != nil {
				return err
			}
			user := auth.CurrentUser(r)
			if meta.Label() == "auth.User" && user.ID == id {
				user = nil // the log cannot point at an account that is gone
			}
			return record(ctx, tx, user, Delete, meta, id, name)
		})
		if orm.IsForeignKeyViolation(err) {
			messages.Error(r, fmt.Sprintf("“%s” cannot be deleted because other objects depend on it.", name))
			return djinn.RedirectTo(path(r, "change", meta, id)), nil
		}
		if err != nil {
			return nil, err
		}
		messages.Success(r, fmt.Sprintf("The %s “%s” was deleted.", meta.VerboseName, name))
		return djinn.RedirectTo(path(r, "list", meta)), nil
	}

	var effects []string
	for _, m := range orm.Models() {
		for _, f := range m.Fields {
			if f.Kind != orm.ForeignKeyField {
				continue
			}
			rel, err := f.Related()
			if err != nil {
				return nil, err
			}
			if rel != meta {
				continue
			}
			n, err := orm.NewQuery(r.DB, m).Filter(orm.Q{f.Name: id}).Count(ctx)
			if err != nil {
				return nil, err
			}
			if n == 0 {
				continue
			}
			label := m.VerboseNamePlural
			if n == 1 {
				label = m.VerboseName
			}
			effects = append(effects, fmt.Sprintf(map[orm.OnDelete]string{
				orm.Cascade:  "%d %s will also be deleted, with anything that depends on them",
				orm.SetNull:  "%d %s will no longer have a " + f.Verbose,
				orm.Restrict: "%d %s must be deleted or changed first",
			}[f.OnDelete], n, label))
		}
	}
	return s.render(r, "delete.html", meta, djinn.Vars{"title": "Delete “" + name + "”?", "effects": effects,
		"back_url": path(r, "change", meta, id)})
}

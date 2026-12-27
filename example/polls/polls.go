package polls

import (
	"embed"
	"fmt"
	"time"

	"djinn"
	"djinn/contrib/admin"
	"djinn/contrib/auth"
	"djinn/contrib/messages"
	"djinn/forms"
	"djinn/orm"
	"djinn/web"
)

//go:embed templates static
var files embed.FS

var App = djinn.App{
	Label:     "polls",
	Models:    []any{Question{}, Choice{}},
	Templates: djinn.Sub(files, "templates"),
	Static:    djinn.Sub(files, "static"),
}

var Routes = []djinn.Route{
	djinn.Path("", index, "index"),
	djinn.Path("<int:id>/", djinn.Methods(detail, "GET", "POST"), "detail"),
	djinn.Path("<int:id>/results/", results, "results"),
}

// RegisterAdmin adds the poll models to an admin site.
func RegisterAdmin(site *admin.Site) {
	admin.Register[Question](site, admin.Options{
		ListDisplay:  []string{"text", "status", "author", "pub_date"},
		ListFilter:   []string{"status"},
		SearchFields: []string{"text", "author__username"},
		Exclude:      []string{"author"},
		BeforeSave: func(r *djinn.Request, obj any, _ *forms.ModelForm) error {
			if q := obj.(*Question); q.ID == 0 {
				q.Author.Set(auth.CurrentUser(r))
			}
			return nil
		},
	})
	admin.Register[Choice](site, admin.Options{
		ListDisplay:  []string{"text", "question", "votes"},
		ListFilter:   []string{"question"},
		SearchFields: []string{"text", "question__text"},
	})
}

// published are the questions visitors may see.
func published(db *orm.DB) orm.QuerySet[Question] {
	return orm.Objects[Question](db).Filter(orm.Q{"pub_date__lte": time.Now()}).Exclude(orm.Q{"status": "draft"})
}

func index(r *djinn.Request) (*djinn.Response, error) {
	questions, err := published(r.DB).SelectRelated("author").Limit(20).All(r.Ctx())
	if err != nil {
		return nil, err
	}
	return djinn.Render(r, "polls/index.html", djinn.Vars{"questions": questions})
}

func load(r *djinn.Request) (*Question, []*Choice, error) {
	q, err := web.Get404(published(r.DB).Get(r.Ctx(), orm.Q{"id": r.ParamInt("id")}))
	if err != nil {
		return nil, nil, err
	}
	choices, err := orm.Objects[Choice](r.DB).Filter(orm.Q{"question": q}).All(r.Ctx())
	return q, choices, err
}

func detail(r *djinn.Request) (*djinn.Response, error) {
	q, choices, err := load(r)
	if err != nil {
		return nil, err
	}
	if !q.IsOpen() {
		return djinn.Redirect(r, "polls:results", q.ID)
	}
	failure := ""
	if r.Method == "POST" {
		// Adding inside the database keeps simultaneous votes from being lost.
		n := int64(0)
		if id := r.POST().Get("choice"); id != "" {
			n, err = orm.Objects[Choice](r.DB).Filter(orm.Q{"question": q, "id__in": known(choices, id)}).
				Update(r.Ctx(), orm.Values{"votes": orm.F("votes").Add(1)})
			if err != nil {
				return nil, err
			}
		}
		if n == 1 {
			messages.Success(r, "Your vote was counted.")
			return djinn.Redirect(r, "polls:results", q.ID)
		}
		failure = "Pick one of the choices, then vote."
	}
	return djinn.Render(r, "polls/detail.html", djinn.Vars{"question": q, "choices": choices, "failure": failure})
}

// known returns the submitted ID if it is one of the choices.
func known(choices []*Choice, id string) []int64 {
	for _, c := range choices {
		if fmt.Sprint(c.ID) == id {
			return []int64{c.ID}
		}
	}
	return nil
}

type result struct {
	*Choice
	Percent int
}

func results(r *djinn.Request) (*djinn.Response, error) {
	q, choices, err := load(r)
	if err != nil {
		return nil, err
	}
	total := 0
	for _, c := range choices {
		total += c.Votes
	}
	list := make([]result, len(choices))
	for i, c := range choices {
		list[i] = result{Choice: c}
		if total > 0 {
			list[i].Percent = c.Votes * 100 / total
		}
	}
	return djinn.Render(r, "polls/results.html", djinn.Vars{"question": q, "results": list, "total": total})
}

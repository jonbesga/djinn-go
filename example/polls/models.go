// Package polls lets visitors vote on questions.
package polls

import (
	"time"

	"djinn/contrib/auth"
	"djinn/orm"
)

type Question struct {
	orm.Model
	Text    string            `orm:"max_length=200;verbose=question"`
	Status  string            `orm:"max_length=10;default=draft;choices=draft:Draft|open:Open|closed:Closed"`
	Author  orm.FK[auth.User] `orm:"null;on_delete=set_null"`
	PubDate time.Time         `orm:"verbose=date published"`
}

func (Question) Meta() orm.Options { return orm.Options{Ordering: []string{"-pub_date"}} }

func (q Question) String() string { return q.Text }

func (q *Question) IsOpen() bool { return q.Status == "open" }

type Choice struct {
	orm.Model
	Question orm.FK[Question]
	Text     string `orm:"max_length=200;verbose=choice"`
	Votes    int    `orm:"default=0"`
}

func (Choice) Meta() orm.Options {
	return orm.Options{Ordering: []string{"id"}, UniqueTogether: [][]string{{"question", "text"}}}
}

func (c Choice) String() string { return c.Text }

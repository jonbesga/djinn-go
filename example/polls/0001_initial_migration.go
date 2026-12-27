package polls

import (
	"djinn/migrations"
	"djinn/orm"
)

func init() {
	migrations.Register(migrations.Migration{
		App:  "polls",
		Name: "0001_initial",
		Dependencies: []migrations.Key{
			{App: "auth", Name: "0001_initial"},
		},
		Operations: []migrations.Operation{
			migrations.CreateModel{
				Name:  "Question",
				Table: "polls_question",
				Fields: []orm.FieldSpec{
					{Name: "id", Kind: orm.AutoField},
					{Name: "text", Kind: orm.CharField, MaxLength: 200},
					{Name: "status", Kind: orm.CharField, MaxLength: 10, Default: "draft"},
					{Name: "author", Kind: orm.ForeignKeyField, Null: true, Index: true, References: "auth.User", OnDelete: orm.SetNull},
					{Name: "pub_date", Kind: orm.DateTimeField},
				},
			},
			migrations.CreateModel{
				Name:  "Choice",
				Table: "polls_choice",
				Fields: []orm.FieldSpec{
					{Name: "id", Kind: orm.AutoField},
					{Name: "question", Kind: orm.ForeignKeyField, Index: true, References: "polls.Question", OnDelete: orm.Cascade},
					{Name: "text", Kind: orm.CharField, MaxLength: 200},
					{Name: "votes", Kind: orm.BigIntegerField, Default: "0"},
				},
				UniqueTogether: [][]string{[]string{"question", "text"}},
			},
		},
	})
}

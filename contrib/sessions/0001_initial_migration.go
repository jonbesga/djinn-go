package sessions

import (
	"djinn/migrations"
	"djinn/orm"
)

func init() {
	migrations.Register(migrations.Migration{
		App:  "sessions",
		Name: "0001_initial",
		Operations: []migrations.Operation{
			migrations.CreateModel{
				Name:  "Session",
				Table: "sessions_session",
				Fields: []orm.FieldSpec{
					{Name: "id", Kind: orm.AutoField},
					{Name: "key_hash", Kind: orm.CharField, MaxLength: 64, Unique: true},
					{Name: "data", Kind: orm.TextField},
					{Name: "expires", Kind: orm.DateTimeField, Index: true},
				},
			},
		},
	})
}

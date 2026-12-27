package admin

import (
	"djinn/migrations"
	"djinn/orm"
)

func init() {
	migrations.Register(migrations.Migration{
		App:  "admin",
		Name: "0001_initial",
		Dependencies: []migrations.Key{
			{App: "auth", Name: "0001_initial"},
		},
		Operations: []migrations.Operation{
			migrations.CreateModel{
				Name:  "LogEntry",
				Table: "admin_logentry",
				Fields: []orm.FieldSpec{
					{Name: "id", Kind: orm.AutoField},
					{Name: "user", Kind: orm.ForeignKeyField, Null: true, Index: true, References: "auth.User", OnDelete: orm.SetNull},
					{Name: "action", Kind: orm.CharField, MaxLength: 10},
					{Name: "label", Kind: orm.CharField, MaxLength: 200},
					{Name: "object_id", Kind: orm.BigIntegerField},
					{Name: "object", Kind: orm.CharField, MaxLength: 200},
					{Name: "time", Kind: orm.DateTimeField, Index: true},
				},
			},
		},
	})
}

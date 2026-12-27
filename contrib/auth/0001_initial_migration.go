package auth

import (
	"djinn/migrations"
	"djinn/orm"
)

func init() {
	migrations.Register(migrations.Migration{
		App:  "auth",
		Name: "0001_initial",
		Operations: []migrations.Operation{
			migrations.CreateModel{
				Name:  "User",
				Table: "auth_user",
				Fields: []orm.FieldSpec{
					{Name: "id", Kind: orm.AutoField},
					{Name: "username", Kind: orm.CharField, MaxLength: 150, Unique: true},
					{Name: "email", Kind: orm.CharField, MaxLength: 254},
					{Name: "first_name", Kind: orm.CharField, MaxLength: 150},
					{Name: "last_name", Kind: orm.CharField, MaxLength: 150},
					{Name: "password", Kind: orm.CharField, MaxLength: 255},
					{Name: "is_active", Kind: orm.BooleanField, Default: "true"},
					{Name: "is_staff", Kind: orm.BooleanField},
					{Name: "is_superuser", Kind: orm.BooleanField},
					{Name: "last_login", Kind: orm.DateTimeField, Null: true},
					{Name: "date_joined", Kind: orm.DateTimeField},
				},
			},
		},
	})
}

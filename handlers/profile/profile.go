package profile

import (
	"go.laravel.com/db"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"

	"app/models"
)

type updateProfile struct {
	Name string `json:"name"`
}

func (f *updateProfile) Rules() validation.Rules {
	return validation.For(f,
		rule.Field(&f.Name, rule.Required, rule.Max(100),
			rule.Message(rule.NotRegex(`\x00`), "The name field must not contain a null character."),
		),
	)
}

func Update(r *web.Request) *web.Response {
	if !r.IsJSON() {
		return web.Invalid("name", "The profile must be submitted as JSON.")
	}

	form, err := r.Validate[updateProfile]()
	if err != nil {
		return web.Fail(err)
	}

	user := models.CurrentUser(r)
	if err := model.Update(r, user, db.Values{"name": form.Name}); err != nil {
		return web.Fail(err)
	}

	return web.JSON(map[string]string{"name": user.Name})
}

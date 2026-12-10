package services

import (
	"context"

	laravel "go.laravel.com"

	"app/services/cloudstorage"
	"app/services/passwordless"
	"app/services/uploadcors"
)

type Services struct {
	Passwordless     *passwordless.Service
	CloudCredentials *cloudstorage.CredentialCipher
	UploadCORS       *uploadcors.Service
}

func Register(app *laravel.Registrar) error {
	env := app.Env()
	factors, err := passwordless.New(passwordless.Config{
		GoogleClientID:     env.String("GOOGLE_CLIENT_ID", ""),
		GoogleClientSecret: env.String("GOOGLE_CLIENT_SECRET", ""),
		GoogleRedirectURL:  env.String("GOOGLE_REDIRECT_URL", ""),
		TOTPIssuer:         app.Config().App.Name,
		PasskeyRPID:        env.String("PASSKEY_RP_ID", ""),
		PasskeyRPName:      env.String("PASSKEY_RP_NAME", app.Config().App.Name),
		PasskeyOrigins:     env.List("PASSKEY_ORIGINS"),
	})
	if err != nil {
		return err
	}
	var cloudCredentials *cloudstorage.CredentialCipher
	if key := app.Config().App.Key; key != "" {
		cloudCredentials, err = cloudstorage.NewCredentialCipher(key)
		if err != nil {
			return err
		}
	}
	app.Services(&Services{
		Passwordless:     factors,
		CloudCredentials: cloudCredentials,
		UploadCORS:       uploadcors.New(uploadcors.NewPostgresStore(cloudCredentials), app.Config().App.URL, []byte(app.Config().App.Key)),
	})
	return nil
}

func From(ctx context.Context) *Services {
	return laravel.ServicesOf[*Services](ctx)
}

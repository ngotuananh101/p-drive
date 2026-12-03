package tests

import (
	"os"
	"testing"

	"go.laravel.com/config"

	"go.laravel.com/laraveltest"

	"app/bootstrap"
)

func New(t testing.TB, with ...laraveltest.Option) *laraveltest.Client {
	with = append([]laraveltest.Option{
		laraveltest.Env(map[string]string{
			"APP_ENV":              "testing",
			"APP_DEBUG":            "true",
			"BCRYPT_ROUNDS":        "4",
			"BROADCAST_CONNECTION": "discard",
			"CACHE_STORE":          "memory",
			"FEATURE_STORE":        "memory",
			"INERTIA_SSR":          "false",
			"MAIL_MAILER":          "log",
			"OTEL_SDK_DISABLED":    "true",
			"QUEUE_CONNECTION":     "sync",
			"SEARCH_ENGINE":        "database",
			"SESSION_DRIVER":       "memory",
			"SMS_SENDER":           "log",
			"WORKFLOW_STORE":       "memory",
		}),
		laraveltest.RefreshDatabase,
	}, with...)

	options := bootstrap.Options()
	if os.Getenv("PDRIVE_USE_CONFIGURED_TEST_DB") == "1" {
		url := config.ReadTestingEnv("../..").String("DATABASE_URL", "")
		if url == "" {
			t.Fatal("PDRIVE_USE_CONFIGURED_TEST_DB requires DATABASE_URL")
		}
		options.Config = laraveltest.Config()
		options.Config.Database.URL = url
	}
	return laraveltest.New(t, options, with...)
}

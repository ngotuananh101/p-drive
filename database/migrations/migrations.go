package migrations

import "go.laravel.com/db"

var All = []db.Migration{
	{Name: "0001_01_01_000000_create_users_table", Run: createUsersTable},
	{Name: "0001_01_01_000001_create_cache_table", Run: createCacheTable},
	{Name: "0001_01_01_000002_create_jobs_table", Run: createJobsTable},
	{Name: "0001_01_01_000003_enforce_single_owner", Run: enforceSingleOwner},
	{Name: "0001_01_01_000004_create_passwordless_tables", Run: createPasswordlessTables},
	{Name: "0001_01_01_000005_create_email_login_tables", Run: createEmailLoginTables},
}

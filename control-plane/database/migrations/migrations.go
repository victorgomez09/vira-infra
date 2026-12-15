package migrations

import "go.laravel.com/db"

var All = []db.Migration{
	{Name: "2026_12_15_152134_create_nodes_table", Run: createNodesTable},
	{Name: "2026_12_15_152149_create_apps_table", Run: createAppsTable},
	{Name: "2026_12_15_152153_create_app_secrets_table", Run: createAppSecretsTable},
	{Name: "2026_12_15_152159_create_placements_table", Run: createPlacementsTable},
	{Name: "2026_12_15_155038_create_routes_table", Run: createRoutesTable},
}

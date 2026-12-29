// CI-only Go tool pins (staticcheck, govulncheck).
//
// This module is never built or imported; it exists so Dependabot's
// gomod ecosystem can see and propose updates for the tool versions
// CI runs. .github/workflows/ci.yml reads the require versions below
// and runs `go run <tool>@<version>`, so a Dependabot bump here is
// the bump CI actually uses. Keep the `tool` directives and the
// require lines in step (Dependabot understands both; the require
// lines are what ci.yml parses).
module example.com/agentic-ci-tools

go 1.26.12

tool (
	golang.org/x/vuln/cmd/govulncheck
	honnef.co/go/tools/cmd/staticcheck
)

require (
	github.com/BurntSushi/toml v1.4.1-0.20240526193622-a339e1f7089c // indirect
	golang.org/x/exp/typeparams v0.0.0-20231108232855-2478ac86f678 // indirect
	golang.org/x/mod v0.44.0 // indirect
	golang.org/x/sync v0.25.0 // indirect
	golang.org/x/sys v0.51.0 // indirect
	golang.org/x/telemetry v0.0.0-20261209163622-71384a4e5764 // indirect
	golang.org/x/tools v0.54.0 // indirect
	golang.org/x/vuln v1.11.0 // indirect
	honnef.co/go/tools v0.8.2 // indirect
)

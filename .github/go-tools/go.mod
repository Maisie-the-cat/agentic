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
	golang.org/x/vuln v1.11.0
	honnef.co/go/tools v0.8.2
)

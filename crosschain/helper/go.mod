// This file exists only to give the crosschain/helper directory its own Go module
// boundary. crosschain/helper has no Go code of its own, and some of
// its npm dependencies ship stray .go files (e.g. flatted's golang port),
// and without this, `go build ./...`/`go vet ./...`/`go test ./...` run from
// the repo root would walk into crosschain/helper/node_modules and try to build
// them. A nested go.mod stops the parent module's ./... at this boundary.
module github.com/stelfin/stelfin/crosschain-helper-unused

go 1.25

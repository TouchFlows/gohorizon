// Package schemas holds the published payload schemas of the job contract, one per handler
// and version, embedded so that the runner and any tool built from this module validates
// against the same bytes (docs/architecture/open-core-design.md §10.10).
package schemas

import _ "embed"

//go:embed provider.fetch-and-store/v1.json
var ProviderFetchAndStoreV1 []byte

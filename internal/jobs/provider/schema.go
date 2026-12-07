package provider

import (
	"bytes"
	"fmt"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/gohorizon/gohorizon/pkg/jobs/schemas"
)

// providerPayloadSchema is compiled once, at start, from the bytes this build embeds. The schema is
// fixed at build time, so one that does not compile is a build fault. Failing at start is the point:
// a failure found at run time would discard every delivery.
var providerPayloadSchema = compilePayloadSchema(schemas.ProviderFetchAndStoreV1)

func compilePayloadSchema(raw []byte) *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		panic(fmt.Sprintf("provider payload schema does not parse: %v", err))
	}
	compiler := jsonschema.NewCompiler()
	// format is an annotation unless asserted, and the observed_at format is part of the contract.
	compiler.AssertFormat()
	const location = "provider.fetch-and-store.v1.json"
	if err := compiler.AddResource(location, doc); err != nil {
		panic(fmt.Sprintf("provider payload schema cannot be added: %v", err))
	}
	schema, err := compiler.Compile(location)
	if err != nil {
		panic(fmt.Sprintf("provider payload schema does not compile: %v", err))
	}
	return schema
}

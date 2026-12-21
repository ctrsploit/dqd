package spec

import _ "embed"

// VMManifestSchemaJSON is the embedded JSON Schema (Draft 2020-12) for vm-manifest.json (Core v2.0).
//
//go:embed schemas/vm-manifest.v2.schema.json
var VMManifestSchemaJSON []byte

// KernelMetaSchemaJSON is the embedded JSON Schema (Draft 2020-12) for kernel-meta.json (v2.0).
//
//go:embed schemas/kernel-meta.v2.schema.json
var KernelMetaSchemaJSON []byte

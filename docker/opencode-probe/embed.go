package opencodeprobe

import "embed"

// Files embeds the Docker build context for the vpngate-oc-probe image so the
// binary can build the image on demand even when invoked outside the repo.
//
//go:embed Dockerfile probe.ts probe_body.json
var Files embed.FS

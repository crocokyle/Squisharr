package version

// Version is the semantic version shared by the Squisharr server and squisharr-node.
// Override at build time with:
// -ldflags="-X github.com/crocokyle/Squisharr/internal/version.Version=x.y.z"
var Version = "1.10.11"
var Version = "1.10.14"

// IsCompatible reports whether a remote node reporting nodeVersion is compatible with this server.
func IsCompatible(nodeVersion string) bool {
	return nodeVersion != "" && nodeVersion == Version
}

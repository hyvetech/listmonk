package urlsign

// Fork: brand hosts. A brand's root URL can have its own path prefix, so
// links on it are signed with that prefix stripped, as Sign() strips the
// install root's.

import "strings"

// WithBasePath returns a copy of s that strips basePath before signing.
// Verification is unchanged: it covers the path the request arrives with.
func (s *Signer) WithBasePath(basePath string) *Signer {
	cp := *s
	cp.basePath = strings.TrimSuffix(basePath, "/")
	return &cp
}

package brands

import (
	"net/mail"
	"strings"
)

// AllowsFrom reports whether from ("Name <addr>" or "addr") uses one of the
// brand's From addresses. Only the address is compared (case-insensitive),
// so the display name may differ. Templated or unparsable values are not
// allowed.
func (b Brand) AllowsFrom(from string) bool {
	p, err := mail.ParseAddress(strings.TrimSpace(from))
	if err != nil {
		return false
	}
	for _, a := range b.FromAddresses {
		if q, err := mail.ParseAddress(a); err == nil && strings.EqualFold(q.Address, p.Address) {
			return true
		}
	}
	return false
}

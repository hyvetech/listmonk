package brands

import (
	"strings"

	"github.com/knadh/listmonk/internal/messenger/email"
	"github.com/knadh/listmonk/internal/utils"
)

// SMTPServer is the subset of an SMTP setting needed to preview routing.
type SMTPServer struct {
	Name               string   `json:"name"`
	Host               string   `json:"host"`
	Enabled            bool     `json:"enabled"`
	ExcludeFromDefault bool     `json:"exclude_from_default"`
	FromAddresses      []string `json:"from_addresses"`
}

// SMTPRoute is the routing preview for one From address on the default
// `email` messenger.
type SMTPRoute struct {
	From string `json:"from"`

	// Matched is true when a server's from_addresses (exact address or
	// domain) matched. Otherwise the message goes to the default pool.
	Matched bool `json:"matched"`

	// Servers lists the server labels ("name (host)" or "host") the message
	// may go to. Multiple servers are picked at random per message.
	Servers []string `json:"servers"`
}

// RouteSMTP mirrors the default e-mail messenger's From routing
// (internal/messenger/email: New and getPool): exact address match first,
// then domain match, else the whole default pool. Disabled servers and
// servers excluded from the default messenger are not in that pool.
func RouteSMTP(servers []SMTPServer, from string) SMTPRoute {
	var (
		pool  []SMTPServer
		pools = map[string][]SMTPServer{}
	)
	for _, s := range servers {
		if !s.Enabled || s.ExcludeFromDefault {
			continue
		}
		pool = append(pool, s)
		for _, a := range s.FromAddresses {
			if key := email.NormalizeAddr(a); key != "" {
				pools[key] = append(pools[key], s)
			}
		}
	}

	out := SMTPRoute{From: from, Servers: labels(pool)}
	if len(pools) == 0 {
		return out
	}

	addr := utils.ParseEmailAddress(from)
	if addr == "" {
		return out
	}

	matched, ok := pools[addr]
	if !ok {
		if _, domain, found := strings.Cut(addr, "@"); found {
			matched, ok = pools[domain]
		}
	}
	if ok {
		out.Matched = true
		out.Servers = labels(matched)
	}

	return out
}

func labels(servers []SMTPServer) []string {
	out := make([]string, 0, len(servers))
	for _, s := range servers {
		if s.Name != "" {
			out = append(out, s.Name+" ("+s.Host+")")
		} else {
			out = append(out, s.Host)
		}
	}
	return out
}

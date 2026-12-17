package engine

import (
	"net/url"
	"strings"

	"github.com/jedwards1230/anyctl/internal/manifest"
	"github.com/jedwards1230/anyctl/internal/pathdeny"
)

// denyRedirectCheck returns the transport CheckRedirect hook that applies the
// service's deny: rules to every redirect hop, so a 3xx from an allowed path
// cannot steer anyctl to a denied one. nil when the service has no rules.
//
// base is the resolved base URL the request was built from. A hop is refused
// when either form of its path matches a rule (fail closed):
//   - the hop's full path, normalized; and
//   - on the base URL's host, the path relative to base's path prefix (the form
//     rules are written in), when the hop sits under that prefix.
//
// With a base_url at the host root the two forms are the same path.
func denyRedirectCheck(svc *manifest.Service, base string) func(method string, u *url.URL) error {
	if len(svc.Deny) == 0 {
		return nil
	}
	rules, err := manifest.CompileDeny(svc)
	if err != nil {
		// Unreachable in practice (checkDeny already compiled the same rules
		// before the first request), but never degrade to "allow".
		cfgErr := checkDeny(svc, "", "/")
		return func(string, *url.URL) error { return cfgErr }
	}
	var baseHost, basePrefix string
	if bu, perr := url.Parse(base); perr == nil {
		baseHost = bu.Host
		if p := pathdeny.Normalize(bu.EscapedPath()); p != "/" {
			basePrefix = p
		}
	}
	return func(method string, u *url.URL) error {
		hop := pathdeny.Normalize(u.EscapedPath())
		if err := pathdeny.Check(rules, method, hop); err != nil {
			return err
		}
		if basePrefix == "" || !strings.EqualFold(u.Host, baseHost) {
			return nil
		}
		n := len(basePrefix)
		if len(hop) < n || !strings.EqualFold(hop[:n], basePrefix) {
			return nil
		}
		switch {
		case len(hop) == n:
			return pathdeny.Check(rules, method, "/")
		case hop[n] == '/':
			return pathdeny.Check(rules, method, hop[n:])
		}
		return nil
	}
}

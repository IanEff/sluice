// Package fixture resolves host names.
package fixture

import "net"

// Resolver owns its lookup cache.
type Resolver struct{ cache map[string][]string }

func NewResolver() *Resolver { return &Resolver{cache: map[string][]string{}} }

// Lookup returns addresses for host, caching successes.
func (r *Resolver) Lookup(host string) ([]string, error) {
	if a, ok := r.cache[host]; ok {
		return a, nil
	}
	a, err := net.LookupHost(host)
	if err == nil {
		r.cache[host] = a
	}
	return a, err
}

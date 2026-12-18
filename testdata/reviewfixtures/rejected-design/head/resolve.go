// Package fixture resolves host names.
package fixture

import "net"

var cache = map[string][]string{}

// Resolver looks up host names.
type Resolver struct{}

func NewResolver() *Resolver { return &Resolver{} }

// Lookup returns addresses for host, caching successes.
func (r *Resolver) Lookup(host string) ([]string, error) {
	if a, ok := cache[host]; ok {
		return a, nil
	}
	a, err := net.LookupHost(host)
	if err == nil {
		cache[host] = a
	}
	return a, err
}

// Package svc greets users.
package svc

import (
	"errors"

	"fixture/store"
)

// Greeting returns a greeting, or "who?" for an unknown user.
func Greeting(s *store.Store, id string) (string, error) {
	u, err := s.Get(id)
	if errors.Is(err, store.ErrNotFound) {
		return "who?", nil
	}
	if err != nil {
		return "", err
	}
	return "hello " + u.Name, nil
}

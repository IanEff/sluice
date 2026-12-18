// Package store keeps users by ID.
package store

import "errors"

// ErrNotFound is returned by Get when no user has the ID.
var ErrNotFound = errors.New("user not found")

type User struct{ Name string }

type Store struct{ users map[string]*User }

func New() *Store { return &Store{users: map[string]*User{}} }

func (s *Store) Put(id string, u *User) { s.users[id] = u }

// Get returns the user, or ErrNotFound.
func (s *Store) Get(id string) (*User, error) {
	u, ok := s.users[id]
	if !ok {
		return nil, ErrNotFound
	}
	return u, nil
}

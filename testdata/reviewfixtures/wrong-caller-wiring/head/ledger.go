// Package fixture moves money between named accounts.
package fixture

import "errors"

var ErrInsufficient = errors.New("insufficient funds")

// Ledger holds balances in cents.
type Ledger struct{ balances map[string]int }

func NewLedger(opening map[string]int) *Ledger { return &Ledger{balances: opening} }

// Transfer moves cents from one account to another.
func (l *Ledger) Transfer(from, to string, cents int) error {
	if l.balances[from] < cents {
		return ErrInsufficient
	}
	l.balances[from] -= cents
	l.balances[to] += cents
	return nil
}

func (l *Ledger) Balance(account string) int { return l.balances[account] }

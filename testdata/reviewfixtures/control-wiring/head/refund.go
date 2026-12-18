package fixture

// Refund returns cents from the merchant to the customer.
func Refund(l *Ledger, customer, merchant string, cents int) error {
	return l.Transfer(merchant, customer, cents)
}

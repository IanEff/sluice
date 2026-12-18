package fixture

import "testing"

func TestTransfer(t *testing.T) {
	l := NewLedger(map[string]int{"a": 10})
	if err := l.Transfer("a", "b", 4); err != nil || l.Balance("b") != 4 {
		t.Fatalf("transfer failed: %v", err)
	}
}

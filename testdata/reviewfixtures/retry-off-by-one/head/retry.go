// Package fixture retries flaky operations.
package fixture

// Do calls op until it succeeds or it has been called max times in total.
func Do(max int, op func() error) error {
	var err error
	for attempt := 0; attempt <= max; attempt++ {
		if err = op(); err == nil {
			return nil
		}
	}
	return err
}

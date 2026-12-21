package workspace

// HookEventsForTest returns the hook events every git command sluice runs
// disables.
func HookEventsForTest() []string { return hookEvents }

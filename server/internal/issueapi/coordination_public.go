package issueapi

// IsCoordination identifies internal notice and coordination issues.
func IsCoordination(repo string, issue map[string]any) bool {
	return coordination(repo, issue)
}

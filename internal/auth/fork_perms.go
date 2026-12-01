package auth

// Fork permissions (permissions.json group "automations").
const (
	// PermAutomationsGet lets a user see sequences (and, later, rules and
	// funnels) on the lists they may see.
	PermAutomationsGet = "automations:get"

	// PermAutomationsManage lets a user create and change them on the lists
	// they may manage.
	PermAutomationsManage = "automations:manage"
)

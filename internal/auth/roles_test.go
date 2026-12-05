package auth

import "testing"

func TestRankOrdersTheRolesLeastToMostPrivileged(t *testing.T) {
	// Every check names a minimum and lets every role above it pass, so the order is what the
	// authorization rests on.
	if !(Rank(RoleViewer) < Rank(RoleOperator) && Rank(RoleOperator) < Rank(RoleAdministrator)) {
		t.Errorf("ranks = viewer %d, operator %d, administrator %d; want strictly increasing",
			Rank(RoleViewer), Rank(RoleOperator), Rank(RoleAdministrator))
	}
}

func TestAnUnrecognisedRoleRanksBelowEveryThresholdInUse(t *testing.T) {
	// The routes require operator or administrator, so a role this service does not know must
	// fall short of both. A typo in a stored role then refuses the action rather than granting it.
	for _, role := range []string{"", "admin", "Administrator", "root"} {
		if Rank(role) >= Rank(RoleOperator) {
			t.Errorf("Rank(%q) = %d, want below operator's %d", role, Rank(role), Rank(RoleOperator))
		}
	}
}

func TestValidRoleAcceptsOnlyTheThreeRoles(t *testing.T) {
	// The configuration accepts an empty role (it means viewer) before it asks ValidRole, so an
	// empty string is refused here and the caller decides what empty means.
	for _, role := range []string{RoleViewer, RoleOperator, RoleAdministrator} {
		if !ValidRole(role) {
			t.Errorf("ValidRole(%q) = false, want true", role)
		}
	}
	for _, role := range []string{"", "admin", "Operator", " operator"} {
		if ValidRole(role) {
			t.Errorf("ValidRole(%q) = true, want false", role)
		}
	}
}

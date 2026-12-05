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

func TestAnUnrecognisedRoleRanksBelowEveryRole(t *testing.T) {
	// A role this service does not know must fall below viewer, the least role there is. Ranking
	// it level with viewer would let it pass any future check that names viewer as its minimum,
	// so a typo in a stored role would grant access instead of refusing it.
	for _, role := range []string{"admin", "Administrator", "root"} {
		if Rank(role) >= Rank(RoleViewer) {
			t.Errorf("Rank(%q) = %d, want below viewer's %d", role, Rank(role), Rank(RoleViewer))
		}
	}
}

func TestAnEmptyRoleRanksAsViewer(t *testing.T) {
	// The configuration reads an empty role as viewer, and a session carries that role, so an
	// empty role must rank with viewer rather than below it.
	if Rank("") != Rank(RoleViewer) {
		t.Errorf("Rank(\"\") = %d, want viewer's %d", Rank(""), Rank(RoleViewer))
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

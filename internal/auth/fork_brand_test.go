package auth

import (
	"reflect"
	"testing"
)

// listUser has get access to lists 1, 2 and 10, and manage access to 2.
func listUser(perms ...string) User {
	u := User{
		UserRoleID:     2,
		PermissionsMap: map[string]struct{}{},
		ListPermissionsMap: map[int]map[string]struct{}{
			1:  {PermListGet: {}},
			2:  {PermListGet: {}, PermListManage: {}},
			10: {PermListGet: {}},
		},
		GetListIDs:    []int{1, 2, 10},
		ManageListIDs: []int{2},
	}
	for _, p := range perms {
		u.PermissionsMap[p] = struct{}{}
	}
	return u
}

func superAdmin() User {
	return User{UserRoleID: SuperAdminRoleID, PermissionsMap: map[string]struct{}{}}
}

// The brand has lists 1, 2 and 3; list 10 is another brand's.
var brandLists = []int{1, 2, 3}

func TestBrandScopeLists(t *testing.T) {
	cases := []struct {
		name     string
		u        User
		wantAll  bool
		wantGet  []int
		wantMng  []int
		filtered []int // FilterListsByPerm(get, 1, 2, 3, 10)
	}{
		{"super admin, unscoped", superAdmin(), true, nil, nil, []int{1, 2, 3, 10}},
		{"per-list user, unscoped", listUser(), false, []int{1, 2, 10}, []int{2}, []int{1, 2, 10}},
		{"lists:get_all, unscoped", listUser(PermListGetAll), true, nil, []int{2}, []int{1, 2, 3, 10}},
	}
	for _, c := range cases {
		all, ids := c.u.GetPermittedLists(PermTypeGet)
		if all != c.wantAll || !reflect.DeepEqual(ids, c.wantGet) {
			t.Errorf("%s: GetPermittedLists(get) = %v %v", c.name, all, ids)
		}
		if got := c.u.FilterListsByPerm(PermTypeGet, []int{1, 2, 3, 10}); !reflect.DeepEqual(got, c.filtered) {
			t.Errorf("%s: FilterListsByPerm = %v", c.name, got)
		}
	}

	scoped := []struct {
		name     string
		u        User
		get, mng []int
		filtered []int
		canGet   map[int]bool
	}{
		{"super admin", superAdmin(), brandLists, brandLists, []int{1, 2, 3}, map[int]bool{1: true, 3: true, 10: false}},
		{"per-list user", listUser(), []int{1, 2}, []int{2}, []int{1, 2}, map[int]bool{1: true, 3: false, 10: false}},
		{"lists:get_all", listUser(PermListGetAll), brandLists, []int{2}, []int{1, 2, 3}, map[int]bool{3: true, 10: false}},
	}
	for _, c := range scoped {
		u := c.u
		u.SetBrandScope(7, brandLists)
		if u.BrandID() != 7 || !u.BrandScoped() {
			t.Errorf("%s: BrandID = %d", c.name, u.BrandID())
		}
		if all, ids := u.GetPermittedLists(PermTypeGet); all || !reflect.DeepEqual(ids, c.get) {
			t.Errorf("%s: scoped GetPermittedLists(get) = %v %v, want false %v", c.name, all, ids, c.get)
		}
		if all, ids := u.GetPermittedLists(PermTypeManage); all || !reflect.DeepEqual(ids, c.mng) {
			t.Errorf("%s: scoped GetPermittedLists(manage) = %v %v, want false %v", c.name, all, ids, c.mng)
		}
		if got := u.FilterListsByPerm(PermTypeGet, []int{1, 2, 3, 10}); !reflect.DeepEqual(got, c.filtered) {
			t.Errorf("%s: scoped FilterListsByPerm = %v, want %v", c.name, got, c.filtered)
		}
		for id, want := range c.canGet {
			if got := u.HasListPerm(PermTypeGet, id) == nil; got != want {
				t.Errorf("%s: scoped HasListPerm(get, %d) = %v, want %v", c.name, id, got, want)
			}
		}
	}
}

func TestBrandScopePermittedListIDs(t *testing.T) {
	u := listUser(PermSubscribersGetAll)
	if got := u.GetPermittedListIDs(PermTypeGet, nil); got != nil {
		t.Errorf("unscoped subscribers:get_all = %v, want nil (all)", got)
	}

	u.SetBrandScope(7, brandLists)
	cases := []struct {
		in, want []int
	}{
		{nil, brandLists},        // All subscribers: the brand's.
		{[]int{10}, []int{-1}},   // Another brand's list: nothing.
		{[]int{1, 10}, []int{1}}, // Mixed: the brand's part.
		{[]int{99}, []int{-1}},   // Unknown list.
	}
	for _, c := range cases {
		if got := u.GetPermittedListIDs(PermTypeGet, c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("scoped GetPermittedListIDs(%v) = %v, want %v", c.in, got, c.want)
		}
	}

	// A brand without lists sees nothing.
	empty := superAdmin()
	empty.SetBrandScope(8, nil)
	if got := empty.GetPermittedListIDs(PermTypeGet, nil); !reflect.DeepEqual(got, []int{-1}) {
		t.Errorf("empty brand: %v", got)
	}
	if all, ids := empty.GetPermittedLists(PermTypeGet); all || len(ids) != 0 {
		t.Errorf("empty brand: GetPermittedLists = %v %v", all, ids)
	}
}

func TestCampaignLists(t *testing.T) {
	u := listUser(PermCampaignsGetAll)
	if all, ids := u.CampaignLists(PermCampaignsGetAll, PermTypeGet); !all || ids != nil {
		t.Errorf("unscoped get_all = %v %v", all, ids)
	}
	u.SetBrandScope(7, brandLists)
	if all, ids := u.CampaignLists(PermCampaignsGetAll, PermTypeGet); all || !reflect.DeepEqual(ids, brandLists) {
		t.Errorf("scoped get_all = %v %v, want the brand's lists", all, ids)
	}

	// Without the blanket permission: permitted lists in the brand.
	v := listUser()
	v.SetBrandScope(7, brandLists)
	if all, ids := v.CampaignLists(PermCampaignsGetAll, PermTypeGet); all || !reflect.DeepEqual(ids, []int{1, 2}) {
		t.Errorf("scoped per-list = %v %v", all, ids)
	}

	// The scope doesn't leak into copies made before it was set.
	w := listUser()
	cp := w
	w.SetBrandScope(7, brandLists)
	if cp.BrandScoped() {
		t.Error("copy is scoped")
	}
}

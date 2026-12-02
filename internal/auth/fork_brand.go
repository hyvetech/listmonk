package auth

// Fork: brand scope. When an admin works in one brand (the brand switcher,
// or the X-Listmonk-Brand header for API clients), every list permission
// check is intersected with that brand's lists. The list-permission methods
// on User are the single choke point for list visibility, so every upstream
// handler that filters by permitted lists becomes brand-scoped through them.

// brandScope is the brand a request works in.
type brandScope struct {
	brandID int
	listIDs []int
	lists   map[int]struct{}
}

// SetBrandScope limits the user's list permissions to a brand's lists.
func (u *User) SetBrandScope(brandID int, listIDs []int) {
	s := &brandScope{brandID: brandID, listIDs: append([]int{}, listIDs...), lists: make(map[int]struct{}, len(listIDs))}
	for _, id := range listIDs {
		s.lists[id] = struct{}{}
	}
	u.brandScope = s
}

// BrandID returns the brand the user works in, or 0 for all brands.
func (u *User) BrandID() int {
	if u.brandScope == nil {
		return 0
	}
	return u.brandScope.brandID
}

// BrandScoped reports whether the user works in one brand.
func (u *User) BrandScoped() bool {
	return u.brandScope != nil
}

// CampaignLists returns what the campaign list filters take: all=true for
// a blanket campaigns permission (allPerm, e.g. campaigns:get_all), else
// the user's permitted lists. Within a brand, the blanket permission means
// all of the brand's lists.
func (u *User) CampaignLists(allPerm string, types PermType) (bool, []int) {
	if u.HasPerm(allPerm) {
		if s := u.brandScope; s != nil {
			return false, s.ids()
		}
		return true, nil
	}
	return u.GetPermittedLists(types)
}

// UnscopedPermittedListIDs is GetPermittedListIDs(types, nil) ignoring the
// brand scope: the lists the user may manage in any brand. The importer
// uses it for existing subscribers, whom a brand import may add to its
// lists while the upsert keeps other brands' names and attributes.
func (u *User) UnscopedPermittedListIDs(types PermType) []int {
	return u.unscoped().GetPermittedListIDs(types, nil)
}

// unscoped returns a copy of the user without the brand scope.
func (u *User) unscoped() *User {
	cp := *u
	cp.brandScope = nil
	return &cp
}

// brandAllows reports whether every list ID (> 0) is in the brand.
func (u *User) brandAllows(listIDs ...int) bool {
	s := u.brandScope
	if s == nil {
		return true
	}
	for _, id := range listIDs {
		if id <= 0 {
			continue
		}
		if _, ok := s.lists[id]; !ok {
			return false
		}
	}
	return true
}

func (u *User) scopedPermittedLists(types PermType) (bool, []int) {
	all, ids := u.unscoped().GetPermittedLists(types)
	if types == 0 || (!all && len(ids) == 0) {
		return false, nil
	}
	if all {
		return false, u.brandScope.ids()
	}
	return false, u.brandScope.filter(ids)
}

func (u *User) scopedFilterListsByPerm(types PermType, listIDs []int) []int {
	return u.brandScope.filter(u.unscoped().FilterListsByPerm(types, listIDs))
}

func (u *User) scopedPermittedListIDs(types PermType, listIDs []int) []int {
	out := u.unscoped().GetPermittedListIDs(types, listIDs)
	if out == nil {
		// All lists: within the brand, all of its lists.
		out = u.brandScope.ids()
	} else {
		out = u.brandScope.filter(out)
	}
	if len(out) == 0 {
		return []int{-1}
	}
	return out
}

func (s *brandScope) ids() []int {
	return append([]int{}, s.listIDs...)
}

// filter returns the IDs that are in the brand, in order.
func (s *brandScope) filter(ids []int) []int {
	out := make([]int, 0, len(ids))
	for _, id := range ids {
		if _, ok := s.lists[id]; ok {
			out = append(out, id)
		}
	}
	return out
}

// BrandHasList reports whether a list is in the brand the user works in
// (always true without a brand).
func (u *User) BrandHasList(listID int) bool {
	return u.brandAllows(listID)
}

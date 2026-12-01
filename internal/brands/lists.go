package brands

import "github.com/knadh/listmonk/models"

// GroupListsByBrand splits lists by brand, keeping the order in which each
// brand first appears.
func GroupListsByBrand(lists []models.List) [][]models.List {
	var (
		out [][]models.List
		idx = map[int]int{}
	)
	for _, l := range lists {
		n, ok := idx[l.BrandID]
		if !ok {
			n = len(out)
			idx[l.BrandID] = n
			out = append(out, nil)
		}
		out[n] = append(out[n], l)
	}
	return out
}

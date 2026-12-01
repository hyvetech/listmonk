package brands

import (
	"reflect"
	"testing"

	"github.com/knadh/listmonk/models"
)

func TestGroupListsByBrand(t *testing.T) {
	l := func(id, brand int) models.List { return models.List{Base: models.Base{ID: id}, BrandID: brand} }

	got := GroupListsByBrand([]models.List{l(1, 2), l(2, 1), l(3, 2), l(4, 1), l(5, 3)})
	want := [][]models.List{{l(1, 2), l(3, 2)}, {l(2, 1), l(4, 1)}, {l(5, 3)}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := GroupListsByBrand(nil); len(got) != 0 {
		t.Errorf("nil: got %v", got)
	}
}

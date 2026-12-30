package knowledge

import (
	"bytes"
	"image"
	"image/png"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLookupReadsOnlyMatchingMaterialInFrameOrder(t *testing.T) {
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"canon.json": {Data: []byte(`{"active_role":"test","roles":[{"id":"test","self":"mira","facts":[
 {"id":"mira","kind":"text","subject":"Мира","summary":"Пилот","aliases":["пилот"]},
 {"id":"hangar","kind":"text","subject":"Ангар","summary":"Закрыт"},
 {"id":"photo","kind":"image","of":"mira","asset":"media/p.png","summary":"Портрет"},
 {"id":"clip","kind":"video","of":"mira","summary":"Улыбка","frames":[{"at_ms":800,"asset":"media/b.png"},{"at_ms":50,"asset":"media/a.png"}]}
 ]}]}`)}}
	for _, path := range []string{"media/p.png", "media/a.png", "media/b.png"} {
		files[path] = &fstest.MapFile{Data: pic.Bytes()}
	}
	idx, err := load(files)
	if err != nil {
		t.Fatal(err)
	}
	got, err := idx.Lookup(t.Context(), "пилот")
	if err != nil || len(got.Images) != 3 || got.Images[0].Label != "photo" || got.Images[1].Label != "clip · 50 мс" || got.Images[2].Label != "clip · 800 мс" || strings.Contains(got.Text, "media/") {
		t.Fatalf("lookup: %+v, %v", got, err)
	}
	other, err := idx.Lookup(t.Context(), "Ангар")
	if err != nil || len(other.Images) != 0 {
		t.Fatalf("irrelevant images: %v, %v", other, err)
	}
}

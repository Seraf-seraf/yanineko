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
 {"id":"mira","kind":"text","subject":"Мира","summary":"Короткие рыжие волосы, зелёная куртка.","aliases":["пилот"]},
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

func TestLookupMatchesParentDescriptionAndRequiresFrameTime(t *testing.T) {
	data := `{"active_role":"pilot","roles":[{"id":"pilot","self":"mira","facts":[
 {"id":"mira","kind":"text","subject":"Мира","summary":"Короткие рыжие волосы, зелёная куртка."},
 {"id":"clip","kind":"video","of":"mira","summary":"Прогулка","frames":[{"at_ms":0,"asset":"media/01.png"}]}
 ]}]}`
	var pic bytes.Buffer
	if err := png.Encode(&pic, image.NewRGBA(image.Rect(0, 0, 2, 2))); err != nil {
		t.Fatal(err)
	}
	files := fstest.MapFS{"canon.json": {Data: []byte(data)}, "media/01.png": {Data: pic.Bytes()}}
	idx, err := load(files)
	if err != nil {
		t.Fatal(err)
	}
	got, err := idx.Lookup(t.Context(), "короткие рыжие волосы зелёная куртка")
	if err != nil || len(got.Images) != 1 || got.Images[0].Label != "clip · 0 мс" {
		t.Errorf("missing reference for matched parent: %+v, %v", got, err)
	}
	files["canon.json"].Data = []byte(strings.Replace(data, `"at_ms":0,`, "", 1))
	if _, err := load(files); err == nil {
		t.Error("missing frame time treated as zero")
	}
}

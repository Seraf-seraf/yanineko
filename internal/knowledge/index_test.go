package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"testing/fstest"
)

func TestDefaultSearchIncludesSeasonPlotAndNamedSideCharacters(t *testing.T) {
	index, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}

	for _, test := range []struct {
		query string
		id    string
	}{
		{query: "кто такая Яку-нэко", id: "anime.yaku"},
		{query: "зависимость Яку в манге", id: "manga.yaku"},
		{query: "что происходит в 12 серии", id: "anime.season1.ep12"},
		{query: "Никотиновый демон", id: "anime.nicotine_demon"},
		{query: "Пенпен-нэко после тайфуна", id: "anime.penpen"},
		{query: "говорящий Король оленей", id: "anime.deer_king"},
	} {
		result, err := index.Search(context.Background(), test.query)
		if err != nil {
			t.Fatalf("Search(%q) error = %v", test.query, err)
		}
		facts := decodeFacts(t, result)
		if len(facts) == 0 || facts[0].ID != test.id {
			t.Errorf("Search(%q) first fact = %#v, want %q", test.query, facts, test.id)
		}
	}
}

func TestSearchReturnsEmptyForUnknownCanonAndRejectsInvalidQuery(t *testing.T) {
	index, err := Default()
	if err != nil {
		t.Fatalf("Default() error = %v", err)
	}
	result, err := index.Search(context.Background(), "факт которого нет в базе")
	if err != nil {
		t.Fatalf("Search(unknown) error = %v", err)
	}
	var response struct {
		Facts []json.RawMessage `json:"facts"`
	}
	if err := json.Unmarshal([]byte(result), &response); err != nil || len(response.Facts) != 0 {
		t.Fatalf("Search(unknown) = (%s, %v), want no facts", result, err)
	}
	if _, err := index.Search(context.Background(), "  "); !errors.Is(err, ErrInvalidQuery) {
		t.Fatalf("Search(blank) error = %v, want ErrInvalidQuery", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := index.Search(canceled, "Янико"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Search(canceled) error = %v, want context.Canceled", err)
	}
}

type searchFact struct {
	ID string `json:"id"`
}

func decodeFacts(t *testing.T, value string) []searchFact {
	t.Helper()
	var response struct {
		Facts []searchFact `json:"facts"`
	}
	if err := json.Unmarshal([]byte(value), &response); err != nil {
		t.Fatalf("decode search result %s: %v", value, err)
	}
	return response.Facts
}

func TestCatalogScopesSearchAndKeepsFileOrder(t *testing.T) {
	data := `{"active_role":"pilot","roles":[
 {"id":"other","self":"other","facts":[{"id":"other","kind":"text","subject":"Ангар","summary":"Чужие данные"}]},
 {"id":"pilot","self":"mira","facts":[
 {"id":"mira","kind":"text","subject":"Мира","summary":"Пилот"},
 {"id":"first","kind":"text","subject":"Ангар","summary":"Ключи на столе"},
 {"id":"another","kind":"text","subject":"Ангар","summary":"Дверь закрыта"}]}]}`
	files := fstest.MapFS{"canon.json": {Data: []byte(data)}}
	index, err := load(files)
	if err != nil {
		t.Fatal(err)
	}
	got, err := index.Search(t.Context(), "Ангар")
	if err != nil {
		t.Fatal(err)
	}
	facts := decodeFacts(t, got)
	if index.Persona().SelfID != "mira" || len(facts) != 2 || facts[0].ID != "first" || facts[1].ID != "another" {
		t.Fatalf("wrong profile or order: %s", got)
	}
	files["canon.json"].Data = []byte(strings.Replace(data, `"id":"first","kind":"text"`, `"id":"first","kind":"image","of":"typo","asset":"photo.jpg"`, 1))
	if _, err = load(files); err == nil || !strings.Contains(err.Error(), "typo") {
		t.Fatalf("missing reference error: %v", err)
	}
}

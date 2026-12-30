package knowledge

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxResults = 8
const maxResultBytes = 12 * 1024
const minimumResultScore = 4
const maxQueryLength = 1000
const maxQueryBytes = 4096

//go:embed canon.json media
var corpus embed.FS

var ErrInvalidQuery = errors.New("invalid world-memory query")

type result struct {
	ID      string `json:"id"`
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Summary string `json:"summary"`
	Source  string `json:"source,omitempty"`
	Of      string `json:"of,omitempty"`
}

func (i *Index) Search(ctx context.Context, query string) (string, error) {
	text, _, err := i.search(ctx, query)
	return text, err
}

type match struct {
	fact
	score int
}

func (i *Index) search(ctx context.Context, query string) (string, []match, error) {
	if i == nil || len(i.items) == 0 || strings.TrimSpace(query) == "" || len(query) > maxQueryBytes || utf8.RuneCountInString(query) > maxQueryLength || strings.ContainsRune(query, '\x00') {
		return "", nil, ErrInvalidQuery
	}
	if err := ctx.Err(); err != nil {
		return "", nil, err
	}
	queryText := normalize(query)
	queryTokens := tokens(queryText)
	if len(queryTokens) == 0 {
		return "", nil, ErrInvalidQuery
	}
	scores := make(map[string]int, len(i.items))
	for _, item := range i.items {
		scores[item.ID] = relevance(queryText, queryTokens, item)
	}
	matches := make([]match, 0, len(i.items))
	for _, item := range i.items {
		score := max(scores[item.ID], scores[item.Of])
		if score >= minimumResultScore {
			matches = append(matches, match{fact: item, score: score})
		}
	}
	sort.SliceStable(matches, func(left int, right int) bool {
		return matches[left].score > matches[right].score
	})
	if len(matches) > maxResults {
		matches = matches[:maxResults]
	}
	results := make([]result, 0, len(matches))
	for _, item := range matches {
		f := item.fact
		results = append(results, result{ID: f.ID, Kind: f.Kind, Subject: f.Subject, Summary: f.Summary, Source: f.Source, Of: f.Of})
	}
	for len(results) > 0 {
		data, err := json.Marshal(struct {
			Query string   `json:"query"`
			Facts []result `json:"facts"`
		}{query, results})
		if err != nil {
			return "", nil, err
		}
		if len(data) <= maxResultBytes {
			return string(data), matches[:len(results)], nil
		}
		results = results[:len(results)-1]
	}
	return `{"query":` + quote(query) + `,"facts":[],"message":"В локальной базе точного факта нет."}`, nil, nil
}

func relevance(query string, queryTokens []string, item fact) int {
	subject := normalize(item.Subject)
	summary := normalize(item.Summary)
	if query == subject {
		return 40
	}
	score := 0
	for _, alias := range item.Aliases {
		aliasText := normalize(alias)
		if aliasText == "" {
			continue
		}
		if query == aliasText {
			score += 32
		} else if containsPhrase(query, aliasText) {
			score += 20
		}
	}
	if containsPhrase(query, subject) || containsPhrase(subject, query) {
		score += 12
	}
	for _, token := range queryTokens {
		if isSearchStopWord(token) {
			continue
		}
		matchedAlias := false
		for _, alias := range item.Aliases {
			if containsToken(tokens(normalize(alias)), token) {
				score += 4
				matchedAlias = true
				break
			}
		}
		if matchedAlias {
			continue
		}
		if containsToken(tokens(subject), token) {
			score += 3
		} else if containsToken(tokens(summary), token) {
			score++
		}
	}
	return score
}

func containsPhrase(text string, phrase string) bool {
	return strings.Contains(" "+text+" ", " "+phrase+" ")
}

func containsToken(values []string, target string) bool {
	for _, value := range values {
		if value == target {
			return true
		}
	}
	return false
}

func isSearchStopWord(token string) bool {
	if len([]rune(token)) < 2 {
		return true
	}
	switch token {
	case "а", "без", "бы", "в", "во", "где", "да", "для", "до", "её", "если", "же", "за", "и", "из", "или", "как", "к", "когда", "кто", "ли", "мне", "на", "над", "не", "нет", "но", "о", "об", "от", "почему", "по", "под", "при", "про", "с", "со", "так", "такая", "такой", "то", "у", "что", "эта", "это", "этот", "я":
		return true
	default:
		return false
	}
}

func normalize(value string) string {
	var output strings.Builder
	for _, character := range strings.ToLower(value) {
		if unicode.IsLetter(character) || unicode.IsDigit(character) {
			output.WriteRune(character)
		} else {
			output.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(output.String()), " ")
}

func tokens(value string) []string {
	return strings.Fields(value)
}

func quote(value string) string {
	encoded, err := json.Marshal(value)
	if err != nil {
		return `""`
	}
	return string(encoded)
}

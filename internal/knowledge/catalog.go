package knowledge

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"strings"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

type document struct {
	Active string    `json:"active_role"`
	Roles  []profile `json:"roles"`
}

type profile struct {
	ID    string `json:"id"`
	Self  string `json:"self"`
	Facts []fact `json:"facts"`
}

type fact struct {
	ID      string   `json:"id"`
	Kind    string   `json:"kind"`
	Subject string   `json:"subject"`
	Aliases []string `json:"aliases"`
	Summary string   `json:"summary"`
	Source  string   `json:"source"`
	Of      string   `json:"of"`
	Asset   string   `json:"asset"`
	Frames  []frame  `json:"frames"`
}

type frame struct {
	AtMS  int    `json:"at_ms"`
	Asset string `json:"asset"`
}

type Index struct {
	files   fs.FS
	items   []fact
	persona domain.Persona
}

func (i *Index) Persona() domain.Persona {
	return i.persona
}

func Default() (*Index, error) {
	return load(corpus)
}

func load(files fs.FS) (*Index, error) {
	data, err := fs.ReadFile(files, "canon.json")
	if err != nil {
		return nil, fmt.Errorf("read catalog: %w", err)
	}
	var doc document
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, fmt.Errorf("decode catalog: %w", err)
	}
	seen := make(map[string]bool)
	var active *Index
	for _, role := range doc.Roles {
		if strings.TrimSpace(role.ID) == "" || seen[role.ID] {
			return nil, fmt.Errorf("invalid or duplicate profile %q", role.ID)
		}
		seen[role.ID] = true
		idx, err := buildIndex(files, role)
		if err != nil {
			return nil, fmt.Errorf("profile %q: %w", role.ID, err)
		}
		if role.ID == doc.Active {
			active = idx
		}
	}
	if active == nil {
		return nil, fmt.Errorf("unknown active profile %q", doc.Active)
	}
	return active, nil
}

func buildIndex(files fs.FS, role profile) (*Index, error) {
	byID := make(map[string]fact, len(role.Facts))
	for _, item := range role.Facts {
		if strings.TrimSpace(item.ID) == "" || byID[item.ID].ID != "" || strings.TrimSpace(item.Summary) == "" {
			return nil, fmt.Errorf("invalid or duplicate fact %q", item.ID)
		}
		byID[item.ID] = item
	}
	self := byID[role.Self]
	if self.Kind != "text" {
		return nil, fmt.Errorf("invalid self %q", role.Self)
	}
	for n := range role.Facts {
		item := &role.Facts[n]
		if item.Of != "" {
			parent := byID[item.Of]
			if parent.Kind != "text" || item.Kind == "text" {
				return nil, fmt.Errorf("invalid reference %q in %q", item.Of, item.ID)
			}
			if item.Subject == "" {
				item.Subject = parent.Subject
			}
			item.Aliases = append(item.Aliases, parent.Subject)
			item.Aliases = append(item.Aliases, parent.Aliases...)
		}
		if strings.TrimSpace(item.Subject) == "" {
			return nil, fmt.Errorf("missing subject for %q", item.ID)
		}
		if err := validateAssets(files, *item); err != nil {
			return nil, err
		}
		switch item.Kind {
		case "text":
		case "image":
			if item.Asset == "" {
				return nil, fmt.Errorf("missing image for %q", item.ID)
			}
		case "video":
			if len(item.Frames) == 0 {
				return nil, fmt.Errorf("missing frames for %q", item.ID)
			}
		default:
			return nil, fmt.Errorf("unknown kind %q for %q", item.Kind, item.ID)
		}
	}
	return &Index{files: files, items: role.Facts, persona: domain.Persona{ID: role.ID, SelfID: self.ID, Subject: self.Subject, Aliases: self.Aliases, Summary: self.Summary}}, nil
}

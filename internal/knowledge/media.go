package knowledge

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"sort"
	"strings"

	"github.com/Seraf-seraf/yanineko/internal/domain"
)

const maxLookupImages = 4
const maxAssetBytes = 4 << 20

func validateAssets(files fs.FS, item fact) error {
	check := func(name string) error {
		if !fs.ValidPath(name) || !strings.HasPrefix(name, "media/") {
			return fmt.Errorf("invalid asset for %q", item.ID)
		}
		info, err := fs.Stat(files, name)
		if err != nil || info.IsDir() || info.Size() <= 0 || info.Size() > maxAssetBytes {
			return fmt.Errorf("unavailable or oversized asset %q for %q", name, item.ID)
		}
		return nil
	}
	switch item.Kind {
	case "text":
		return nil
	case "image":
		return check(item.Asset)
	case "video":
		if len(item.Frames) == 0 {
			return fmt.Errorf("missing frames for %q", item.ID)
		}
		for _, f := range item.Frames {
			if f.AtMS == nil || *f.AtMS < 0 {
				return fmt.Errorf("missing or invalid frame time for %q", item.ID)
			}
			if err := check(f.Asset); err != nil {
				return err
			}
		}
		sort.SliceStable(item.Frames, func(i, j int) bool { return *item.Frames[i].AtMS < *item.Frames[j].AtMS })
		return nil
	default:
		return fmt.Errorf("unknown kind %q for %q", item.Kind, item.ID)
	}
}

func (i *Index) Lookup(ctx context.Context, query string) (domain.ToolOutput, error) {
	text, results, err := i.search(ctx, query)
	if err != nil {
		return domain.ToolOutput{}, err
	}
	output := domain.ToolOutput{Text: text}
	seen := make(map[string]bool)
	attach := func(asset, label string) {
		if seen[asset] || len(output.Images) >= maxLookupImages {
			return
		}
		seen[asset] = true
		data, err := fs.ReadFile(i.files, asset)
		if err != nil {
			return
		}
		mime := http.DetectContentType(data)
		if mime != "image/jpeg" && mime != "image/png" {
			return
		}
		output.Images = append(output.Images, domain.ToolImage{Key: asset, Label: label, Image: domain.Image{Data: data, MIMEType: mime}})
	}
	for _, item := range results {
		if err := ctx.Err(); err != nil {
			return domain.ToolOutput{}, err
		}
		switch item.Kind {
		case "image":
			attach(item.Asset, item.ID)
		case "video":
			for _, frame := range item.Frames {
				attach(frame.Asset, fmt.Sprintf("%s · %d мс", item.ID, *frame.AtMS))
			}
		}
	}
	return output, nil
}

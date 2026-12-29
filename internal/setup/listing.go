package setup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/auron-labs/appops/internal/android"
	"github.com/auron-labs/appops/internal/gplay"
)

// listing is the project's store listing in one language.
type listing struct {
	locale string
	// text is nil when the project holds only images for the language.
	text   *gplay.Text
	images []imageSet
}

// imageSet is every image of one type, in the order the store shows them.
type imageSet struct {
	kind          string
	files, hashes []string
}

// Listing brings the app's Google Play listing in line with the project's
// files. Languages and image types that the project has no files for stay as
// they are.
func (e *Env) Listing(ctx context.Context) error {
	e.Report.Section("Store listing")
	err := e.listing(ctx)
	if err != nil && e.Check {
		e.Report.Missingf("the store listing: %v", err)
		return nil
	}
	return err
}

func (e *Env) listing(ctx context.Context) error {
	r := e.Report
	cfg := e.Config.Android
	local, err := readListings(e.Config.Path(cfg.Listing))
	if err != nil {
		return err
	}
	_, key, err := e.playKey(ctx)
	if err != nil {
		return err
	}
	if key == nil {
		return errNoServiceAccount
	}
	if err := android.CheckAccess(ctx, e.PlayURL, key, cfg.Package); err != nil {
		return fmt.Errorf("%s in Play Console: %w", cfg.Package, err)
	}

	// Holds the service account's key for the length of the run.
	work, err := os.MkdirTemp("", "appops-")
	if err != nil {
		return fmt.Errorf("making a directory for the service account key: %w", err)
	}
	defer func() { _ = os.RemoveAll(work) }()
	play := &gplay.Client{Run: e.Run, Package: cfg.Package, KeyFile: filepath.Join(work, "service-account.json"), Dir: work}
	if err := os.WriteFile(play.KeyFile, key, 0o600); err != nil {
		return fmt.Errorf("writing the service account key: %w", err)
	}

	edit, err := play.CreateEdit(ctx)
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = play.DeleteEdit(context.WithoutCancel(ctx), edit)
		}
	}()
	remote, err := play.Listings(ctx, edit)
	if err != nil {
		return err
	}

	var updated []string
	for _, l := range local {
		text, exists := remote[l.locale]
		if !exists && l.text == nil {
			return fmt.Errorf("Google Play has no %s listing to add images to: add title.txt, short_description.txt and full_description.txt for it", l.locale)
		}
		var changes []string
		if l.text != nil && (!exists || *l.text != normalize(text)) {
			changes = append(changes, "text")
			if !e.Check {
				if err := play.UpdateListing(ctx, edit, l.locale, *l.text); err != nil {
					return fmt.Errorf("%s: %w", l.locale, err)
				}
			}
		}
		for _, set := range l.images {
			var have []string
			if exists {
				if have, err = play.ImageHashes(ctx, edit, l.locale, set.kind); err != nil {
					return fmt.Errorf("%s: %w", l.locale, err)
				}
			}
			// Google does not document the order it lists images in, so a
			// difference in order alone is not taken for a change.
			if slices.Equal(slices.Sorted(slices.Values(have)), slices.Sorted(slices.Values(set.hashes))) {
				continue
			}
			changes = append(changes, set.kind)
			if !e.Check {
				if err := play.ReplaceImages(ctx, edit, l.locale, set.kind, set.files); err != nil {
					return fmt.Errorf("%s: %w", l.locale, err)
				}
			}
		}
		switch {
		case len(changes) == 0:
			r.Foundf("%s", l.locale)
		case e.Check:
			r.Missingf("%s in %s: run 'appops android listing'", strings.Join(changes, ", "), l.locale)
		default:
			updated = append(updated, fmt.Sprintf("%s in %s", strings.Join(changes, ", "), l.locale))
		}
	}
	if len(updated) == 0 {
		return nil
	}

	sent, err := play.CommitEdit(ctx, edit)
	if err != nil {
		return err
	}
	committed = true
	for _, change := range updated {
		r.Didf("updated %s", change)
	}
	if !sent {
		r.Notef("Google Play does not review this app's changes by itself: send them for review under Publishing overview in Play Console")
	}
	return nil
}

// imageKinds are the image types of a listing, as Google Play and fastlane
// name them, and whether a listing has several.
var imageKinds = map[string]bool{
	"featureGraphic":       false,
	"icon":                 false,
	"phoneScreenshots":     true,
	"sevenInchScreenshots": true,
	"tenInchScreenshots":   true,
	"tvBanner":             false,
	"tvScreenshots":        true,
	"wearScreenshots":      true,
}

// readListings reads a directory in the layout of fastlane's Android metadata,
// with one directory for each language.
func readListings(dir string) ([]listing, error) {
	locales, err := visible(dir)
	if err != nil {
		return nil, err
	}
	var listings []listing
	for _, locale := range locales {
		if !locale.IsDir() {
			continue
		}
		path := filepath.Join(dir, locale.Name())
		l := listing{locale: locale.Name()}
		if l.text, err = readText(path); err != nil {
			return nil, err
		}
		if l.images, err = readImages(filepath.Join(path, "images")); err != nil {
			return nil, err
		}
		if l.text != nil || len(l.images) > 0 {
			listings = append(listings, l)
		}
	}
	if len(listings) == 0 {
		return nil, fmt.Errorf("%s has no listing: add a directory for each language, such as en-US/title.txt", dir)
	}
	return listings, nil
}

func readText(dir string) (*gplay.Text, error) {
	var text gplay.Text
	var absent []string
	found := false
	for _, field := range []struct {
		file     string
		into     *string
		required bool
	}{
		{"title.txt", &text.Title, true},
		{"short_description.txt", &text.ShortDescription, true},
		{"full_description.txt", &text.FullDescription, true},
		{"video.txt", &text.Video, false},
	} {
		data, err := os.ReadFile(filepath.Join(dir, field.file))
		switch {
		case errors.Is(err, fs.ErrNotExist):
			if field.required {
				absent = append(absent, field.file)
			}
		case err != nil:
			return nil, fmt.Errorf("reading the store listing: %w", err)
		default:
			found = true
			*field.into = string(data)
		}
	}
	if !found {
		return nil, nil
	}
	// An update writes every field, so an absent one would be emptied.
	if len(absent) > 0 {
		return nil, fmt.Errorf("%s has no %s", dir, strings.Join(absent, " or "))
	}
	text = normalize(text)
	return &text, nil
}

// normalize makes a file's text comparable with what Google Play returns.
func normalize(t gplay.Text) gplay.Text {
	clean := func(s string) string { return strings.TrimSpace(strings.ReplaceAll(s, "\r\n", "\n")) }
	return gplay.Text{
		Title:            clean(t.Title),
		ShortDescription: clean(t.ShortDescription),
		FullDescription:  clean(t.FullDescription),
		Video:            clean(t.Video),
	}
}

func readImages(dir string) ([]imageSet, error) {
	entries, err := visible(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var sets []imageSet
	for _, entry := range entries {
		path := filepath.Join(dir, entry.Name())
		kind := entry.Name()
		if !entry.IsDir() {
			kind = strings.TrimSuffix(kind, filepath.Ext(kind))
		}
		several, known := imageKinds[kind]
		if !known || several != entry.IsDir() {
			return nil, fmt.Errorf("%s is not an image Google Play takes: use one of featureGraphic.png, icon.png and tvBanner.png, or a directory named phoneScreenshots, sevenInchScreenshots, tenInchScreenshots, tvScreenshots or wearScreenshots", path)
		}
		set := imageSet{kind: kind, files: []string{path}}
		if several {
			files, err := visible(path)
			if err != nil {
				return nil, err
			}
			set.files = nil
			for _, file := range files {
				set.files = append(set.files, filepath.Join(path, file.Name()))
			}
		}
		for _, file := range set.files {
			data, err := os.ReadFile(file)
			if err != nil {
				return nil, fmt.Errorf("reading the store listing: %w", err)
			}
			sum := sha256.Sum256(data)
			set.hashes = append(set.hashes, hex.EncodeToString(sum[:]))
		}
		if len(set.files) > 0 {
			sets = append(sets, set)
		}
	}
	return sets, nil
}

// visible lists a directory by name, without hidden files such as .DS_Store.
func visible(dir string) ([]fs.DirEntry, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("reading the store listing: %w", err)
	}
	return slices.DeleteFunc(entries, func(entry fs.DirEntry) bool { return strings.HasPrefix(entry.Name(), ".") }), nil
}

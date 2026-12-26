package hooks

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/chalkos-dev/chalkos/pkg/command"
)

// ReasonCatalogLimit means that the hook cannot return a complete listing within its limits.
const ReasonCatalogLimit = "CATALOG_LIMIT"

var errCatalogLimit = errors.New("registry catalog limit")

const (
	maxRepositories = 1024
	maxTags         = 4096
	maxPages        = 2048
	maxPageBytes    = 1 << 20
	maxListingBytes = 8 << 20
	digestWorkers   = 4
)

// catalogScan holds the limits that the catalog and all tag listings share.
type catalogScan struct {
	client       *http.Client
	pages, bytes int
}

func catalogImages(ctx context.Context, c *http.Client) ([]RegistryImage, error) {
	scan := catalogScan{client: c}
	repos, err := scan.list(ctx, "/v2/_catalog", "repositories", maxRepositories)
	if err != nil {
		return nil, err
	}
	slices.Sort(repos)
	images := []RegistryImage{}
	for _, repo := range repos {
		if len(repo) > 255 {
			return nil, fmt.Errorf("%w: repository name exceeds 255 bytes", errCatalogLimit)
		}
		tags, err := scan.list(ctx, "/v2/"+repo+"/tags/list", "tags", maxTags-len(images))
		if err != nil {
			return nil, err
		}
		slices.Sort(tags)
		for _, tag := range tags {
			if len(tag) > 128 {
				return nil, fmt.Errorf("%w: tag exceeds 128 bytes", errCatalogLimit)
			}
			images = append(images, RegistryImage{Repository: repo, Tag: tag})
		}
	}
	// Finish pagination before any HEAD requests. Each worker fills distinct
	// slots in the sorted output, regardless of the order responses arrive.
	if err := resolveImages(ctx, c, images); err != nil {
		return nil, err
	}
	if err := checkCatalogSize(images); err != nil {
		return nil, err
	}
	return images, nil
}

func checkCatalogSize(images []RegistryImage) error {
	// Reserve space for the hook envelope and protojson whitespace per row.
	data, err := json.Marshal(RegistryCatalog{Images: images})
	if err != nil {
		return err
	}
	if len(data)+8*len(images) > command.MaxOutput-4096 {
		return fmt.Errorf("%w: listing too large for the hook response", errCatalogLimit)
	}
	return nil
}

func resolveImages(ctx context.Context, c *http.Client, images []RegistryImage) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	for start := range min(len(images), digestWorkers) {
		wg.Go(func() {
			for i := start; i < len(images) && ctx.Err() == nil; i += digestWorkers {
				img := &images[i]
				digest, err := resolve(ctx, c, img.Repository, img.Tag)
				if err != nil {
					cancel(err)
					return
				}
				if len(digest) > 256 {
					cancel(fmt.Errorf("%w: digest exceeds 256 bytes", errCatalogLimit))
					return
				}
				img.Digest = digest
			}
		})
	}
	wg.Wait()
	return context.Cause(ctx)
}

func (s *catalogScan) list(ctx context.Context, endpoint, field string, remaining int) ([]string, error) {
	var all []string
	seen := map[string]bool{}
	for cursor := ""; ; {
		if seen[cursor] {
			return nil, fmt.Errorf("%w: repeated pagination cursor for %s", errCatalogLimit, endpoint)
		}
		seen[cursor] = true
		path := endpoint + "?n=1000"
		if cursor != "" {
			path += "&last=" + url.QueryEscape(cursor)
		}
		items, next, err := s.page(ctx, path, field)
		if err != nil {
			return nil, err
		}
		if len(items) > remaining-len(all) {
			return nil, fmt.Errorf("%w: more than %d repositories or %d tags across the node", errCatalogLimit, maxRepositories, maxTags)
		}
		all = append(all, items...)
		if next == "" {
			return all, nil
		}
		cursor = next
	}
}

func (s *catalogScan) page(ctx context.Context, path, field string) ([]string, string, error) {
	if s.pages >= maxPages {
		return nil, "", fmt.Errorf("%w: more than %d pages", errCatalogLimit, maxPages)
	}
	s.pages++
	accepted := []int{http.StatusOK}
	if field == "tags" {
		// A repository whose images were all pushed by digest has no tags, and the registry answers
		// 404 NAME_UNKNOWN for them.
		accepted = append(accepted, http.StatusNotFound)
	}
	resp, err := registryDo(ctx, s.client, http.MethodGet, path, accepted...)
	if err != nil {
		return nil, "", err
	}
	defer resp.Body.Close()
	limit := min(maxPageBytes, maxListingBytes-s.bytes)
	body, err := io.ReadAll(io.LimitReader(resp.Body, int64(limit)+1))
	if err != nil {
		return nil, "", err
	}
	if len(body) > limit {
		return nil, "", fmt.Errorf("%w: more than %d bytes per page or %d total", errCatalogLimit, maxPageBytes, maxListingBytes)
	}
	s.bytes += len(body)
	if resp.StatusCode == http.StatusNotFound {
		return nil, "", nil
	}
	var page map[string]json.RawMessage
	if err := json.Unmarshal(body, &page); err != nil {
		return nil, "", fmt.Errorf("read %s: %w", field, err)
	}
	var items []string
	if err := json.Unmarshal(page[field], &items); err != nil {
		return nil, "", fmt.Errorf("read %s: %w", field, err)
	}
	cursor, err := nextCursor(resp)
	return items, cursor, err
}

// The local distribution registry returns a single relative link with a
// last cursor. Keep the original endpoint and page size on every request.
func nextCursor(resp *http.Response) (string, error) {
	link := resp.Header.Get("Link")
	if link == "" {
		return "", nil
	}
	target, rel, _ := strings.Cut(link, ";")
	u, err := url.ParseRequestURI(strings.Trim(target, "<>"))
	if err != nil || u.IsAbs() || u.Path != resp.Request.URL.Path || strings.TrimSpace(rel) != `rel="next"` {
		return "", fmt.Errorf("%w: invalid next page link", errCatalogLimit)
	}
	cursor := u.Query().Get("last")
	if cursor == "" || len(cursor) > 255 {
		return "", fmt.Errorf("%w: invalid pagination cursor", errCatalogLimit)
	}
	return cursor, nil
}

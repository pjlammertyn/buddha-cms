package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"buddha-cms/internal/content"
	"buddha-cms/internal/renderer"
)

func writeFileIfChangedWithCompression(targetPath string, data []byte) (bool, error) {
	if existing, err := os.ReadFile(targetPath); err == nil && bytes.Equal(existing, data) {
		// Also ensure .gz and .br exist
		_, errGz := os.Stat(targetPath + ".gz")
		_, errBr := os.Stat(targetPath + ".br")
		if errGz == nil && errBr == nil {
			return false, nil
		}
	}
	if err := os.WriteFile(targetPath, data, 0o644); err != nil {
		return false, err
	}
	if gz, err := compressGzip(data); err == nil {
		_ = os.WriteFile(targetPath+".gz", gz, 0o644)
	}
	if br, err := compressBrotli(data); err == nil {
		_ = os.WriteFile(targetPath+".br", br, 0o644)
	}
	return true, nil
}

// writeRobotsAndSitemap writes dist/robots.txt and incrementally updates dist/sitemap.xml.
// Unchanged routes preserve their existing <lastmod> timestamps from the cached sitemap.xml;
// when nothing changed and both files already exist, neither file is rewritten.
func writeRobotsAndSitemap(
	outDir string,
	site *content.SiteData,
	schemas []*content.Schema,
	ds DirtySet,
	deleted []string,
	baseURLOverride string,
	now time.Time,
) (robotsWritten bool, sitemapWritten bool, err error) {
	baseURL := strings.TrimRight(strings.TrimSpace(baseURLOverride), "/")
	if baseURL == "" {
		baseURL = strings.TrimRight(strings.TrimSpace(site.Settings.SiteURL), "/")
	}
	if baseURL == "" {
		baseURL = "https://example.com"
	}

	robotsPath := filepath.Join(outDir, "robots.txt")
	robotsBytes := renderer.BuildRobotsTxt(baseURL, false)
	robotsWritten, err = writeFileIfChangedWithCompression(robotsPath, robotsBytes)
	if err != nil {
		return false, false, fmt.Errorf("write robots.txt: %w", err)
	}

	sitemapPath := filepath.Join(outDir, "sitemap.xml")
	existingRaw, readErr := os.ReadFile(sitemapPath)
	sitemapMissing := os.IsNotExist(readErr)

	hasRouteChanges := ds.FullRebuild || ds.Index || ds.AnyEntitiesDirty() || len(ds.Overviews) > 0 || len(deleted) > 0
	baseURLChanged := !sitemapMissing && !strings.Contains(string(existingRaw), "<loc>"+baseURL+"/")
	if !sitemapMissing && !hasRouteChanges && !baseURLChanged {
		return robotsWritten, false, nil
	}

	dirtyRoutes := make(map[string]bool)
	if ds.Index {
		dirtyRoutes["/"] = true
		for _, lang := range site.Settings.Languages {
			dirtyRoutes["/"+lang+"/"] = true
			for _, sc := range schemas {
				if sc == nil || sc.IsSingleton() {
					continue
				}
				if sc.Overview.Enabled {
					dirtyRoutes[sc.OverviewRoute(lang)] = true
				}
			}
		}
	}
	for _, sc := range schemas {
		if sc == nil || sc.IsSingleton() {
			continue
		}
		if ds.Overviews[sc.Name] && sc.Overview.Enabled {
			for _, lang := range site.Settings.Languages {
				dirtyRoutes[sc.OverviewRoute(lang)] = true
			}
		}
		for id := range ds.Entities[sc.Name] {
			if e, ok := site.Entities[sc.Name][id]; ok {
				dirtyRoutes[content.NormalizeRoute(e.Route)] = true
			}
		}
	}

	existingLastMods := renderer.ParseSitemapLastMods(existingRaw)
	sitemapBytes, err := renderer.BuildSitemapXML(site, schemas, baseURL, dirtyRoutes, ds.FullRebuild, existingLastMods, now)
	if err != nil {
		return robotsWritten, false, err
	}
	sitemapWritten, err = writeFileIfChangedWithCompression(sitemapPath, sitemapBytes)
	if err != nil {
		return robotsWritten, false, fmt.Errorf("write sitemap.xml: %w", err)
	}
	return robotsWritten, sitemapWritten, nil
}

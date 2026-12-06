package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Integration test against the real DuckDB CLI. Skipped when duckdb is not on PATH
// (e.g. CI runners), so it never makes the default test run flaky.
func TestCatalogAIPendingLifecycle_DuckDB(t *testing.T) {
	base := t.TempDir()
	if resolveDuckDBExe(base) == "" {
		t.Skip("duckdb CLI not found on PATH; skipping DuckDB integration test")
	}
	cfg := defaultConfig(base)
	dbPath := filepath.Join(base, "Data", "catalog.duckdb")
	_ = os.MkdirAll(filepath.Dir(dbPath), 0755)
	m := NewCatalogManager(base, cfg, dbPath, nil)
	stopped := false
	defer func() {
		if !stopped {
			m.Stop()
		}
	}()

	older := CatalogRecord{FilePath: filepath.Join(base, "a.png"), MediaType: "still", CapturedAt: "2026-01-01 10:00:00", SceneNote: "メモ"}
	newer := CatalogRecord{FilePath: filepath.Join(base, "b.gif"), MediaType: "gif", CapturedAt: "2026-01-02 10:00:00"}
	if !m.EnqueueUpsert(older) || !m.EnqueueUpsert(newer) {
		t.Fatal("enqueue upsert failed")
	}

	var pending []CatalogRecord
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		recs, err := m.ListAIPending(10, nil)
		if err == nil && len(recs) == 2 {
			pending = recs
			break
		}
		time.Sleep(200 * time.Millisecond)
	}
	if len(pending) != 2 {
		t.Fatalf("expected 2 pending rows, got %d", len(pending))
	}
	if pending[0].FileName != "b.gif" || pending[1].FileName != "a.png" {
		t.Errorf("pending must be newest first: %s, %s", pending[0].FileName, pending[1].FileName)
	}
	if n, err := m.CountAIPending(); err != nil || n != 2 {
		t.Errorf("CountAIPending = %d, %v; want 2", n, err)
	}
	if recs, err := m.ListAIPending(10, []string{pending[0].ID}); err != nil || len(recs) != 1 || recs[0].ID != pending[1].ID {
		t.Errorf("exclude filter failed: %v %+v", err, recs)
	}

	// A plain user edit must not flag the row as AI-analyzed
	plain := mergeCatalogAIPatch(pending[1], LocalAIAnalysis{}, true)
	plain.MarkAIEnriched = false
	if _, err := m.UpdateEditable(plain); err != nil {
		t.Fatalf("plain update: %v", err)
	}
	if n, _ := m.CountAIPending(); n != 2 {
		t.Errorf("plain edit changed pending count to %d", n)
	}

	updated, err := m.UpdateEditable(mergeCatalogAIPatch(pending[1], LocalAIAnalysis{Caption: "AI説明", Tags: []string{"AIタグ"}}, true))
	if err != nil {
		t.Fatalf("AI update: %v", err)
	}
	if !updated.AIEnriched || updated.SceneNote != "メモ / AI説明" || updated.Tags != "AIタグ" {
		t.Errorf("unexpected AI-updated row: enriched=%v note=%q tags=%q", updated.AIEnriched, updated.SceneNote, updated.Tags)
	}
	if n, _ := m.CountAIPending(); n != 1 {
		t.Errorf("CountAIPending after AI update = %d, want 1", n)
	}

	m.Stop()
	stopped = true
	if _, err := m.UpdateEditable(plain); err == nil {
		t.Error("UpdateEditable after Stop must fail instead of respawning duckdb")
	}
	if _, err := m.ListAIPending(1, nil); err == nil {
		t.Error("ListAIPending after Stop must fail")
	}
}

func TestCatalogFacets_CrossProgramMotifs_AndFileStatUpdate(t *testing.T) {
	base := t.TempDir()
	if resolveDuckDBExe(base) == "" {
		t.Skip("duckdb CLI not found on PATH; skipping DuckDB integration test")
	}
	cfg := defaultConfig(base)
	dbPath := filepath.Join(base, "Data", "catalog.duckdb")
	_ = os.MkdirAll(filepath.Dir(dbPath), 0755)
	m := NewCatalogManager(base, cfg, dbPath, nil)
	defer m.Stop()

	fp1 := filepath.Join(base, "w1.png")
	fp2 := filepath.Join(base, "w2.png")
	if !m.EnqueueUpsert(CatalogRecord{
		FilePath: fp1, MediaType: "still", CapturedAt: "2026-12-01 21:00:00",
		Program: "作品ワン", Tags: "通常カット, 大根のかつらむきフォルダ, 薔薇フレーム", FileSize: 100,
	}) || !m.EnqueueUpsert(CatalogRecord{
		FilePath: fp2, MediaType: "still", CapturedAt: "2026-12-02 21:00:00",
		Program: "作品ツー", Tags: "大根桂剥き, 固有タグ単発", FileSize: 200,
	}) {
		t.Fatal("enqueue failed")
	}

	var fac map[string]any
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if d, err := m.Facets(""); err == nil {
			if tot, _ := d["total"].(int); tot == 2 {
				fac = d
				break
			}
		}
		time.Sleep(200 * time.Millisecond)
	}
	if fac == nil {
		t.Fatal("timed out waiting for facets")
	}
	motifs, _ := fac["crossProgramMotifs"].([]CrossProgramMotif)
	if len(motifs) != 1 || motifs[0].Tag != "大根桂剥き" || motifs[0].ProgramCount != 2 || motifs[0].ItemCount != 2 {
		t.Fatalf("unexpected crossProgramMotifs: %+v", motifs)
	}

	if !m.EnqueueFileStatUpdate(fp1, 4567, 1796560000) {
		t.Fatal("EnqueueFileStatUpdate failed")
	}
	var updatedSz int64
	deadline = time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if rec, err := m.GetByID(CanonicalFileID(fp1)); err == nil && rec != nil && rec.FileSize == 4567 {
			updatedSz = rec.FileSize
			break
		}
		time.Sleep(150 * time.Millisecond)
	}
	if updatedSz != 4567 {
		t.Fatalf("expected updated FileSize 4567, got %d", updatedSz)
	}
}

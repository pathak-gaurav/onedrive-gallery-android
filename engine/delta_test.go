package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func deltaRoot() M { return M{"id": "root", "name": "OneDrive", "root": M{}, "folder": M{}} }
func deltaFile(id, parent, name, hash string) M {
	return M{"id": id, "name": name, "parentReference": M{"id": parent}, "size": float64(42), "file": M{"mimeType": "image/jpeg", "hashes": M{"quickXorHash": hash}}, "eTag": "etag"}
}
func deltaFolder(id, parent, name string) M {
	return M{"id": id, "name": name, "parentReference": M{"id": parent}, "folder": M{}, "eTag": "etag"}
}
func verificationTransport(base transportFunc, entries ...M) transportFunc {
	return transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/children") {
			parent := "root"
			parts := strings.Split(r.URL.Path, "/")
			for i, part := range parts {
				if part == "items" && i+2 < len(parts) {
					parent = parts[i+1]
				}
			}
			values := []any{}
			for _, entry := range entries {
				if str(child(entry, "parentReference"), "id") == parent {
					values = append(values, entry)
				}
			}
			return responseJSON(200, M{"value": values}), nil
		}
		return base.RoundTrip(r)
	})
}
func setupDelta(t *testing.T) {
	t.Helper()
	previous := cacheDir
	cacheDir = t.TempDir()
	canceled.Store(false)
	t.Cleanup(func() { cacheDir = previous; canceled.Store(false) })
}
func TestLiveMatchAppearsBeforeLastCloudPage(t *testing.T) {
	setupDelta(t)
	waiting := make(chan struct{})
	release := make(chan struct{})
	result := make(chan error, 1)
	file := deltaFile("a", "root", "a.jpg", "same")
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "page2") {
			close(waiting)
			select {
			case <-release:
			case <-r.Context().Done():
				return nil, r.Context().Err()
			}
			return responseJSON(200, M{"value": []any{}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		return responseJSON(200, M{"value": []any{deltaRoot(), file}, "@odata.nextLink": graphRoot + "/page2"}), nil
	})
	client = &http.Client{Transport: verificationTransport(base, file)}
	go func() { _, e := doScan(context.Background(), M{"mode": "all"}); result <- e }()
	select {
	case <-waiting:
	case <-time.After(5 * time.Second):
		t.Fatal("First page was not published")
	}
	if got, _ := match(42, "same"); got["status"] != "uploaded" {
		t.Fatal("First-page match was delayed")
	}
	if got, _ := match(99, ""); got["status"] != "pending" {
		t.Fatal("Incomplete scan claimed missing")
	}
	close(release)
	if e := <-result; e != nil {
		t.Fatal(e)
	}
	if got, _ := match(99, ""); got["status"] != "missing" {
		t.Fatal("Complete index did not classify unmatched original")
	}
}
func TestInterruptedScanResumesItsSavedNextPage(t *testing.T) {
	setupDelta(t)
	requests := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if requests == 1 {
			return responseJSON(200, M{"value": []any{deltaRoot(), deltaFile("a", "root", "a.jpg", "same")}, "@odata.nextLink": graphRoot + "/resume"}), nil
		}
		return responseJSON(403, M{"error": M{"message": "offline"}}), nil
	})}
	if _, e := syncDelta(context.Background(), false); e == nil {
		t.Fatal("Incomplete scan succeeded")
	}
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.String() != graphRoot+"/resume" {
			t.Fatal("Restarted enumeration instead of resuming")
		}
		return responseJSON(200, M{"value": []any{deltaFile("b", "root", "b.jpg", "other")}, "@odata.deltaLink": graphRoot + "/changes"}), nil
	})}
	items, e := syncDelta(context.Background(), false)
	if e != nil || len(items) != 2 || requests != 3 {
		t.Fatalf("%v %v requests=%d", items, e, requests)
	}
}
func TestDeltaRefreshReadsOnlyChangesAndResolvesRenamedFolder(t *testing.T) {
	setupDelta(t)
	c := &deltaCache{Nodes: map[string]M{"root": deltaRoot(), "folder": {"id": "folder", "name": "Old", "folder": M{}, "parentReference": M{"id": "root"}}, "a": deltaFile("a", "root", "gone.jpg", "same")}, Complete: true, Delta: graphRoot + "/changes"}
	if e := saveDelta(c); e != nil {
		t.Fatal(e)
	}
	requests := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if r.URL.String() != graphRoot+"/changes" {
			t.Fatal("Did not use the saved change feed")
		}
		return responseJSON(200, M{"value": []any{M{"id": "folder", "name": "Renamed"}, M{"id": "a", "deleted": M{}}, deltaFile("b", "folder", "new.jpg", "other")}, "@odata.deltaLink": graphRoot + "/changes2"}), nil
	})}
	items, e := syncDelta(context.Background(), false)
	if e != nil || requests != 1 || len(items) != 1 || items[0].Path != "Renamed/new.jpg" {
		t.Fatalf("%+v %v requests=%d", items, e, requests)
	}
	if got, _ := match(42, "same"); got["status"] != "missing" {
		t.Fatal("Deleted cloud original still matched")
	}
}
func TestExpiredDeltaTokenRebuildsWithoutOldMatches(t *testing.T) {
	setupDelta(t)
	saveDelta(&deltaCache{Nodes: map[string]M{"root": deltaRoot(), "a": deltaFile("a", "root", "old.jpg", "old")}, Complete: true, Delta: graphRoot + "/expired"})
	requests := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requests++
		if strings.Contains(r.URL.Path, "expired") {
			return responseJSON(410, M{"error": M{"message": "expired"}}), nil
		}
		return responseJSON(200, M{"value": []any{deltaRoot(), deltaFile("b", "root", "new.jpg", "new")}, "@odata.deltaLink": graphRoot + "/fresh"}), nil
	})}
	items, e := syncDelta(context.Background(), false)
	if e != nil || requests != 2 || len(items) != 1 || items[0].ID != "b" {
		t.Fatalf("%+v %v", items, e)
	}
}

func TestVerifiedScanFindsFoldersDeltaMissed(t *testing.T) {
	setupDelta(t)
	visible := deltaFile("visible", "root", "visible.jpg", "visible-hash")
	folder := deltaFolder("folder", "root", "Archive")
	hidden := deltaFile("hidden", "folder", "nested.jpg", "deep-hash")
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), visible}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
	client = &http.Client{Transport: verificationTransport(base, visible, folder, hidden)}
	items, err := syncDelta(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	paths := map[string]string{}
	for _, item := range items {
		paths[item.ID] = item.Path
	}
	if len(items) != 2 || paths["hidden"] != "Archive/nested.jpg" || paths["visible"] != "visible.jpg" {
		t.Fatalf("verification did not restore the complete folder tree: %+v", paths)
	}
	if got, _ := match(42, "deep-hash"); got["status"] != "uploaded" {
		t.Fatal("a file missing from delta stayed invisible after verification")
	}
}

func TestVerifiedScanRecursesBeyondOneFolderLevel(t *testing.T) {
	setupDelta(t)
	visible := deltaFile("visible", "root", "visible.jpg", "visible-hash")
	parts := []string{"Archive", "2024", "Trips", "Originals", "Edits"}
	entries := []M{visible}
	parent := "root"
	for i, name := range parts {
		id := fmt.Sprintf("folder-%d", i)
		entries = append(entries, deltaFolder(id, parent, name))
		parent = id
	}
	deep := deltaFile("deep", parent, "deep.jpg", "deep-hash")
	entries = append(entries, deep)
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), visible}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
	client = &http.Client{Transport: verificationTransport(base, entries...)}
	items, err := syncDelta(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(parts, "/") + "/deep.jpg"
	found := false
	for _, item := range items {
		if item.ID == "deep" && item.Path == want {
			found = true
		}
	}
	if !found {
		t.Fatalf("deep verification did not restore %s: %+v", want, items)
	}
	if got, _ := match(42, "deep-hash"); got["status"] != "uploaded" {
		t.Fatal("deeply nested file stayed invisible after verification")
	}
}

func TestFolderScanRecursesBeyondOneFolderLevel(t *testing.T) {
	setupDelta(t)
	parts := []string{"Archive", "2024", "Trips", "Originals", "Edits"}
	entries := []M{}
	parent := "root"
	for i, name := range parts {
		id := fmt.Sprintf("folder-%d", i)
		entries = append(entries, deltaFolder(id, parent, name))
		parent = id
	}
	entries = append(entries, deltaFile("deep", parent, "deep.jpg", "deep-hash"))
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
	client = &http.Client{Transport: verificationTransport(base, entries...)}
	items, err := scan(context.Background(), "root", "")
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(parts, "/") + "/deep.jpg"
	if len(items) != 1 || items[0].Path != want {
		t.Fatalf("folder scan did not recurse to %s: %+v", want, items)
	}
}

func TestMissingDeltaChecksumsAreRepaired(t *testing.T) {
	setupDelta(t)
	unhashed := deltaFile("missing-hash", "root", "photo.jpg", "")
	repaired := deltaFile("missing-hash", "root", "photo.jpg", "repaired")
	batches := 0
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "POST" && strings.HasSuffix(r.URL.Path, "/$batch") {
			batches++
			return responseJSON(200, M{"responses": []any{M{"id": "1", "status": 200, "body": repaired}}}), nil
		}
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), unhashed}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
	client = &http.Client{Transport: verificationTransport(base, unhashed)}
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if batches != 1 {
		t.Fatalf("expected one checksum repair batch, got %d", batches)
	}
	if got, _ := match(42, "repaired"); got["status"] != "uploaded" {
		t.Fatalf("repaired checksum did not match: %+v", got)
	}
}

func TestVerificationPreservesUnchangedChecksums(t *testing.T) {
	setupDelta(t)
	hashed := deltaFile("same-file", "root", "photo.jpg", "known")
	unhashed := deltaFile("same-file", "root", "photo.jpg", "")
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), hashed}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
	client = &http.Client{Transport: verificationTransport(base, unhashed)}
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if got, _ := match(42, "known"); got["status"] != "uploaded" {
		t.Fatalf("unchanged checksum was not preserved: %+v", got)
	}
}

func TestRecentlyVerifiedScanDoesNotRecrawlEveryFolder(t *testing.T) {
	setupDelta(t)
	file := deltaFile("a", "root", "a.jpg", "same")
	cache := &deltaCache{Drive: "", Nodes: map[string]M{"root": deltaRoot(), "a": file}, Complete: true, Delta: graphRoot + "/changes", Verified: time.Now().Format(time.RFC3339)}
	if err := saveDelta(cache); err != nil {
		t.Fatal(err)
	}
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.HasSuffix(r.URL.Path, "/children") || strings.HasSuffix(r.URL.Path, "/root") {
			return nil, errors.New("recent verification was not reused")
		}
		return responseJSON(200, M{"value": []any{}, "@odata.deltaLink": graphRoot + "/changes2"}), nil
	})}
	items, err := syncDelta(context.Background(), true)
	if err != nil || len(items) != 1 {
		t.Fatalf("%+v %v", items, err)
	}
}

func TestVerificationFollowsPaginatedChildrenAtDepth(t *testing.T) {
	setupDelta(t)
	visible := deltaFile("visible", "root", "visible.jpg", "visible-hash")
	parts := []string{"Archive", "2023", "2024", "Trips", "Spring", "Originals", "RAW", "Keepers"}
	entries := []M{visible}
	parent := "root"
	for i, name := range parts {
		id := fmt.Sprintf("folder-%d", i)
		entries = append(entries, deltaFolder(id, parent, name))
		parent = id
	}
	leaf := parent
	filler := []M{}
	for i := 0; i < 250; i++ {
		filler = append(filler, deltaFile(fmt.Sprintf("filler-%d", i), leaf, fmt.Sprintf("filler-%d.jpg", i), "filler-hash"))
	}
	deep := deltaFile("deep", leaf, "deep.jpg", "deep-hash")
	childPages := 0
	base := transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), visible}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/children") && strings.Contains(r.URL.Path, leaf) {
			childPages++
			page := r.URL.Query().Get("page")
			if page == "" {
				values := []any{}
				for _, f := range filler[:200] {
					values = append(values, f)
				}
				return responseJSON(200, M{"value": values, "@odata.nextLink": graphRoot + "/drives//items/" + leaf + "/children?page=2"}), nil
			}
			if page == "2" {
				values := []any{}
				for _, f := range filler[200:] {
					values = append(values, f)
				}
				return responseJSON(200, M{"value": values, "@odata.nextLink": graphRoot + "/drives//items/" + leaf + "/children?page=3"}), nil
			}
			return responseJSON(200, M{"value": []any{deep}}), nil
		}
		if r.Method == "GET" && strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if r.Method == "GET" && strings.Contains(r.URL.Path, "/children") {
			parts := strings.Split(r.URL.Path, "/")
			parent := "root"
			for i, part := range parts {
				if part == "items" && i+2 < len(parts) {
					parent = parts[i+1]
				}
			}
			values := []any{}
			for _, entry := range entries {
				if str(child(entry, "parentReference"), "id") == parent {
					values = append(values, entry)
				}
			}
			return responseJSON(200, M{"value": values}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
	client = &http.Client{Transport: base}
	items, err := syncDelta(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if childPages != 3 {
		t.Fatalf("paginated children were not fully followed: %d pages", childPages)
	}
	want := strings.Join(parts, "/") + "/deep.jpg"
	paths := map[string]string{}
	for _, item := range items {
		paths[item.ID] = item.Path
	}
	if paths["deep"] != want {
		t.Fatalf("file on the last paginated page at depth 8 missing: got %q want %q", paths["deep"], want)
	}
	if len(items) != 252 {
		t.Fatalf("expected 252 files (visible + 250 fillers + deep), got %d", len(items))
	}
	if got, _ := match(42, "deep-hash"); got["status"] != "uploaded" {
		t.Fatal("deep paginated file stayed invisible after verification")
	}
}

func TestFolderScanFollowsPaginatedChildren(t *testing.T) {
	setupDelta(t)
	deep := deltaFile("deep", "root", "last.jpg", "deep-hash")
	pages := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/children") {
			pages++
			if r.URL.Query().Get("page") == "" {
				return responseJSON(200, M{"value": []any{}, "@odata.nextLink": graphRoot + "/drives//items/root/children?page=2"}), nil
			}
			return responseJSON(200, M{"value": []any{deep}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	items, err := scan(context.Background(), "root", "")
	if err != nil {
		t.Fatal(err)
	}
	if pages != 2 || len(items) != 1 || items[0].ID != "deep" {
		t.Fatalf("folder scan did not follow children pagination: pages=%d items=%+v", pages, items)
	}
}

func TestVerificationCrawlNeverEmptiesTheMatchingIndex(t *testing.T) {
	setupDelta(t)
	file := deltaFile("a", "root", "a.jpg", "same")
	client = &http.Client{Transport: verificationTransport(transportFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	}), file)}
	publishIndexLocked([]Item{{ID: "sentinel", Size: 42, Hash: "same"}}, false)
	if _, err := scanCloudNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(index) != 1 || index[0].ID != "sentinel" {
		t.Fatalf("verification crawl replaced the matching index: %+v", index)
	}
}

func TestVerificationFailureStillCompletesScan(t *testing.T) {
	setupDelta(t)
	file := deltaFile("a", "root", "a.jpg", "same")
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), file}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/children") {
			return responseJSON(500, M{"error": M{"message": "verification backend unavailable"}}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	items, err := syncDelta(context.Background(), true)
	if err != nil {
		t.Fatalf("scan must complete from the delta feed when verification fails: %v", err)
	}
	if len(items) != 1 {
		t.Fatalf("delta files missing after failed verification: %+v", items)
	}
	if got, _ := match(42, "same"); got["status"] != "uploaded" {
		t.Fatal("delta match unavailable after failed verification")
	}
	if got, _ := match(99, ""); got["status"] != "missing" {
		t.Fatalf("scan did not complete after failed verification: %+v", got)
	}
	mu.Lock()
	verifyErr := scanInfo["verifyError"]
	mu.Unlock()
	if verifyErr == nil || verifyErr == "" {
		t.Fatal("verification failure was not surfaced in scan info")
	}
	if saved := loadDelta(""); saved.Verified != "" {
		t.Fatal("failed verification was recorded as verified")
	}
}

func TestPausingDuringVerificationDoesNotCompleteScan(t *testing.T) {
	setupDelta(t)
	file := deltaFile("a", "root", "a.jpg", "same")
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), file}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/children") {
			canceled.Store(true)
			return responseJSON(200, M{"value": []any{}}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	if _, err := syncDelta(context.Background(), true); err == nil {
		t.Fatal("scan completed while paused during verification")
	}
	if got, _ := match(99, ""); got["status"] != "pending" {
		t.Fatalf("paused scan classified originals as missing: %+v", got)
	}
}

func TestChangedContentCannotKeepAnOmittedOldChecksum(t *testing.T) {
	node := deltaFile("a", "root", "photo.jpg", "old")
	node = mergeDelta(node, M{"id": "a", "eTag": "new", "file": M{"mimeType": "image/jpeg"}})
	if toItem(node, "").Hash != "" {
		t.Fatal("Old hash survived a changed file")
	}
}
func TestPhoneDeletionRequiresFreshCloudOriginal(t *testing.T) {
	publishIndexLocked(fixture(), false)
	if !strings.Contains(Call("verifyMatch", `{"size":99,"hash":"unseen"}`), "error") {
		t.Fatal("Unmatched original allowed phone deletion during a partial scan")
	}
	client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return responseJSON(200, M{"id": "a", "size": 42, "file": M{"hashes": M{"quickXorHash": "same"}}}), nil
	})}
	if !strings.Contains(Call("verifyMatch", `{"size":42,"hash":"same"}`), `"verified":true`) {
		t.Fatal("Fresh positive match could not be verified before scan completion")
	}
	publishIndexLocked(fixture(), true)
	client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return responseJSON(200, M{"id": "a", "size": 42, "file": M{"hashes": M{"quickXorHash": "changed"}}}), nil
	})}
	if !strings.Contains(Call("verifyMatch", `{"size":42,"hash":"same"}`), "error") {
		t.Fatal("A stale cloud match allowed phone deletion")
	}
	client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) { return nil, errors.New("offline") })}
	if !strings.Contains(Call("verifyMatch", `{"size":42,"hash":"same"}`), "error") {
		t.Fatal("Network failure allowed phone deletion")
	}
}

func BenchmarkLargeLibraryMatch(b *testing.B) {
	items := make([]Item, 100000)
	for i := range items {
		items[i] = Item{ID: fmt.Sprint(i), Size: int64(i + 1), Hash: "hash"}
	}
	publishIndexLocked(items, true)
	b.Run("indexed", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			got, _ := match(100000, "hash")
			if got["status"] != "uploaded" {
				b.Fatal("missing match")
			}
		}
	})
	b.Run("previous_linear_lookup", func(b *testing.B) {
		for i := 0; i < b.N; i++ {
			found := false
			for _, item := range index {
				if item.Size == 100000 && item.Hash == "hash" {
					found = true
				}
			}
			if !found {
				b.Fatal("missing match")
			}
		}
	})
}

func TestDeltaMatchesStayVisibleDuringVerification(t *testing.T) {
	setupDelta(t)
	publishIndexLocked(nil, false)
	file := deltaFile("a", "root", "a.jpg", "same")
	seen := ""
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/delta"):
			return responseJSON(200, M{"value": []any{deltaRoot(), file}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		case strings.HasSuffix(r.URL.Path, "/children"):
			got, _ := match(42, "same")
			seen = str(got, "status")
			return responseJSON(200, M{"value": []any{file}}), nil
		}
		return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
	})}
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if seen != "uploaded" {
		t.Fatalf("file already returned by delta is %q while folders are being verified", seen)
	}
}

func TestVerificationProgressDoesNotOverwriteFileCount(t *testing.T) {
	setupDelta(t)
	files := []any{deltaRoot()}
	for _, id := range []string{"a", "b", "c"} {
		files = append(files, deltaFile(id, "root", id+".jpg", id))
	}
	duringFiles := -1
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		switch {
		case strings.Contains(r.URL.Path, "/delta"):
			return responseJSON(200, M{"value": files, "@odata.deltaLink": graphRoot + "/changes"}), nil
		case strings.HasSuffix(r.URL.Path, "/children"):
			mu.Lock()
			duringFiles, _ = scanInfo["files"].(int)
			mu.Unlock()
			values := []any{}
			for _, entry := range files[1:] {
				values = append(values, entry)
			}
			return responseJSON(200, M{"value": values}), nil
		}
		return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
	})}
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if duringFiles != 3 {
		t.Fatalf("verification overwrote the indexed file count: got %d, want 3", duringFiles)
	}
	mu.Lock()
	verifyFiles, _ := scanInfo["verifyFiles"].(int)
	verifyFolders, _ := scanInfo["verifyFolders"].(int)
	mu.Unlock()
	if verifyFiles != 3 || verifyFolders != 1 {
		t.Fatalf("verification progress missing from separate counters: files=%d folders=%d", verifyFiles, verifyFolders)
	}
}

func TestDeadSavedDeltaLinkRebuildsOnce(t *testing.T) {
	setupDelta(t)
	if err := saveDelta(&deltaCache{Drive: "", Nodes: map[string]M{"root": deltaRoot(), "old": deltaFile("old", "root", "old.jpg", "old")}, Next: graphRoot + "/dead"}); err != nil {
		t.Fatal(err)
	}
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if strings.Contains(r.URL.Path, "/dead") {
			return responseJSON(400, M{"error": M{"message": "invalid continuation token"}}), nil
		}
		return responseJSON(200, M{"value": []any{deltaRoot(), deltaFile("new", "root", "new.jpg", "new")}, "@odata.deltaLink": graphRoot + "/fresh"}), nil
	})}
	items, err := syncDelta(context.Background(), false)
	if err != nil {
		t.Fatalf("saved dead link did not rebuild: %v", err)
	}
	if calls != 2 || len(items) != 1 || items[0].ID != "new" {
		t.Fatalf("unexpected rebuild result: calls=%d items=%+v", calls, items)
	}
}

func TestDeadFreshDeltaLinkDoesNotRebuildForever(t *testing.T) {
	setupDelta(t)
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		return responseJSON(400, M{"error": M{"message": "bad first request"}}), nil
	})}
	if _, err := syncDelta(context.Background(), false); err == nil {
		t.Fatal("a fresh bad delta request was hidden by a rebuild")
	}
	if calls != 1 {
		t.Fatalf("fresh bad link was retried as a rebuild loop: %d calls", calls)
	}
}

func TestThrottledChecksumRepairItemIsRetried(t *testing.T) {
	setupDelta(t)
	batches := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		batches++
		if batches == 1 {
			return responseJSON(200, M{"responses": []any{M{"id": "1", "status": 429, "headers": M{"Retry-After": "1"}}}}), nil
		}
		return responseJSON(200, M{"responses": []any{M{"id": "1", "status": 200, "body": deltaFile("a", "root", "a.jpg", "fixed")}}}), nil
	})}
	cache := &deltaCache{Nodes: map[string]M{"a": deltaFile("a", "root", "a.jpg", "")}}
	if err := repairMissingHashes(context.Background(), cache); err != nil {
		t.Fatalf("throttled checksum was not retried: %v", err)
	}
	if len(missingChecksumIDs(cache.Nodes)) != 0 || batches != 2 {
		t.Fatalf("checksum still missing after %d batch(es)", batches)
	}
}

func TestChecksumRepairContinuesAfterFailedBatch(t *testing.T) {
	setupDelta(t)
	nodes := map[string]M{}
	for i := 0; i < 20; i++ {
		id := fmt.Sprintf("a%02d", i)
		nodes[id] = deltaFile(id, "root", id+".jpg", "")
	}
	nodes["z"] = deltaFile("z", "root", "z.jpg", "")
	batches := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		batches++
		if batches == 1 {
			return responseJSON(400, M{"error": M{"message": "batch shape rejected"}}), nil
		}
		return responseJSON(200, M{"responses": []any{M{"id": "1", "status": 200, "body": deltaFile("z", "root", "z.jpg", "fixed")}}}), nil
	})}
	cache := &deltaCache{Nodes: nodes}
	err := repairMissingHashes(context.Background(), cache)
	if err == nil {
		t.Fatal("failed batch was not reported")
	}
	if batches != 2 {
		t.Fatalf("repair stopped after the failed batch: %d batch(es)", batches)
	}
	if str(child(child(cache.Nodes["z"], "file"), "hashes"), "quickXorHash") != "fixed" {
		t.Fatalf("later checksum batch was not applied: %+v", cache.Nodes["z"])
	}
}

func TestMissingDeltaParentIsFetched(t *testing.T) {
	setupDelta(t)
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), deltaFile("o", "folder", "o.jpg", "h")}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.Contains(r.URL.Path, "/items/folder") {
			return responseJSON(200, deltaFolder("folder", "root", "Recovered")), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	items, err := syncDelta(context.Background(), false)
	if err != nil {
		t.Fatalf("missing parent was not fetched: %v", err)
	}
	if len(items) != 1 || items[0].Path != "Recovered/o.jpg" {
		t.Fatalf("orphan path did not resolve after fetching its parent: %+v", items)
	}
}

func TestUnresolvableOrphanCompletesButNeverCountsAsMissingOrBackedUp(t *testing.T) {
	setupDelta(t)
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), deltaFile("o", "gone", "o.jpg", "h"), deltaFile("a", "root", "a.jpg", "same")}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.Contains(r.URL.Path, "/items/gone") {
			return responseJSON(404, M{"error": M{"message": "not found"}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	items, err := syncDelta(context.Background(), false)
	if err != nil {
		t.Fatalf("one orphan blocked scan completion: %v", err)
	}
	if len(items) != 2 {
		t.Fatalf("unresolved orphan should stay visible for cautious review: %+v", items)
	}
	for _, hash := range []string{"h", "different"} {
		got, _ := match(42, hash)
		if got["status"] != "unknown" {
			t.Fatalf("unresolved same-size orphan classified hash %q as %v", hash, got["status"])
		}
	}
}

func TestOrphanFlagClearsWhenParentArrivesInLaterDelta(t *testing.T) {
	setupDelta(t)
	file := deltaFile("o", "gone", "o.jpg", "h")
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), file}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.Contains(r.URL.Path, "/items/gone") {
			return responseJSON(404, M{"error": M{"message": "not found"}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	if _, err := syncDelta(context.Background(), false); err != nil {
		t.Fatal(err)
	}
	if got, _ := match(42, "h"); got["status"] != "unknown" {
		t.Fatalf("unresolved orphan was not cautious before repair: %+v", got)
	}
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.URL.String() == graphRoot+"/changes" {
			return responseJSON(200, M{"value": []any{deltaFolder("gone", "root", "Recovered")}, "@odata.deltaLink": graphRoot + "/changes2"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	items, err := syncDelta(context.Background(), false)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 1 || items[0].Path != "Recovered/o.jpg" {
		t.Fatalf("resolved orphan did not regain its cloud path: %+v", items)
	}
	if got, _ := match(42, "h"); got["status"] != "uploaded" {
		t.Fatalf("resolved orphan still cannot match: %+v", got)
	}
}

func sharedShortcutFixture() M {
	return M{"id": "shortcut", "name": "Family Photos", "parentReference": M{"id": "root"}, "folder": M{}, "remoteItem": M{"id": "remote-root", "parentReference": M{"driveId": "shared-drive"}, "folder": M{}}, "eTag": "etag"}
}
func sharedScanTransport(t *testing.T, remoteRequests *[]string) http.RoundTripper {
	t.Helper()
	shortcut := sharedShortcutFixture()
	personalFile := deltaFile("personal-copy", "root", "personal.jpg", "shared-hash")
	sharedFile := deltaFile("shared-file", "remote-root", "shared.jpg", "shared-hash")
	return transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), shortcut, personalFile}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if strings.Contains(r.URL.Path, "/drives/shared-drive/items/remote-root/children") {
			*remoteRequests = append(*remoteRequests, r.URL.Path)
			return responseJSON(200, M{"value": []any{sharedFile}}), nil
		}
		if strings.Contains(r.URL.Path, "/children") {
			return responseJSON(200, M{"value": []any{shortcut, personalFile}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})
}

func TestSharedFolderContentsAreMatchOnlyWhenEnabled(t *testing.T) {
	setupDelta(t)
	remoteRequests := []string{}
	client = &http.Client{Transport: sharedScanTransport(t, &remoteRequests)}
	result, err := doScan(context.Background(), M{"mode": "all", "includeShared": true})
	if err != nil {
		t.Fatal(err)
	}
	if len(remoteRequests) == 0 {
		t.Fatal("shared folder was not enumerated")
	}
	got, _ := match(42, "shared-hash")
	var sharedMatch *Item
	if matches, ok := got["matches"].([]Item); ok {
		for i, item := range matches {
			if item.ID == "shared-file" {
				sharedMatch = &matches[i]
			}
		}
	}
	if sharedMatch == nil {
		t.Fatalf("shared exact original did not match: %+v", got)
	}
	if !sharedMatch.Shared || sharedMatch.DriveID != "shared-drive" || sharedMatch.Path != "Family Photos/shared.jpg" {
		t.Fatalf("shared match lost its drive or location: %+v", sharedMatch)
	}
	report := result.(M)["report"].(report)
	if len(report.Groups) != 0 {
		t.Fatalf("shared files were offered for duplicate deletion: %+v", report.Groups)
	}
}

func TestSharedFolderContentsStaySkippedByDefault(t *testing.T) {
	setupDelta(t)
	remoteRequests := []string{}
	client = &http.Client{Transport: sharedScanTransport(t, &remoteRequests)}
	_, err := doScan(context.Background(), M{"mode": "all"})
	if err != nil {
		t.Fatal(err)
	}
	if len(remoteRequests) != 0 {
		t.Fatalf("shared folder was enumerated without the setting: %v", remoteRequests)
	}
	got, _ := match(42, "shared-hash")
	if matches, ok := got["matches"].([]Item); ok {
		for _, item := range matches {
			if item.ID == "shared-file" {
				t.Fatal("shared file matched while the setting was off")
			}
		}
	}
}

func TestSharedFolderRefreshesWithoutFullVerification(t *testing.T) {
	setupDelta(t)
	shortcut := sharedShortcutFixture()
	sharedFiles := []M{deltaFile("shared-file", "remote-root", "shared.jpg", "shared-hash")}
	remoteRequests, personalCrawls := 0, 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), shortcut}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.Contains(r.URL.Path, "/changes") {
			return responseJSON(200, M{"value": []any{}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if strings.Contains(r.URL.Path, "/drives/shared-drive/items/remote-root/children") {
			remoteRequests++
			values := []any{}
			for _, file := range sharedFiles {
				values = append(values, file)
			}
			return responseJSON(200, M{"value": values}), nil
		}
		if strings.Contains(r.URL.Path, "/children") {
			personalCrawls++
			return responseJSON(200, M{"value": []any{shortcut}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	if _, err := doScan(context.Background(), M{"mode": "all", "includeShared": true}); err != nil {
		t.Fatal(err)
	}
	remoteRequests, personalCrawls = 0, 0
	sharedFiles = append(sharedFiles, deltaFile("new-shared-file", "remote-root", "new.jpg", "new-hash"))
	if _, err := doScan(context.Background(), M{"mode": "all", "includeShared": true}); err != nil {
		t.Fatal(err)
	}
	if remoteRequests == 0 {
		t.Fatal("shared folder was not refreshed on the incremental scan")
	}
	if personalCrawls != 0 {
		t.Fatalf("shared refresh reran the full personal verification crawl %d times", personalCrawls)
	}
	got, _ := match(42, "new-hash")
	matched := false
	if matches, ok := got["matches"].([]Item); ok {
		for _, item := range matches {
			matched = matched || item.ID == "new-shared-file"
		}
	}
	if !matched {
		t.Fatalf("new shared file was not visible after incremental refresh: %+v", got)
	}
}

func TestVerificationCrawlUsesBoundedConcurrency(t *testing.T) {
	setupDelta(t)
	folders := []any{}
	for i := 0; i < 8; i++ {
		id := fmt.Sprintf("f%d", i)
		folders = append(folders, deltaFolder(id, "root", id))
	}
	active, maxActive := 0, 0
	var concurrencyMu sync.Mutex
	client = &http.Client{Transport: verificationTransport(transportFunc(func(r *http.Request) (*http.Response, error) {
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	}), folders[0].(M), folders[1].(M), folders[2].(M), folders[3].(M), folders[4].(M), folders[5].(M), folders[6].(M), folders[7].(M))}
	// verificationTransport answers instantly; wrap it with concurrency measurement for folder children.
	base := client.Transport
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/items/f") {
			concurrencyMu.Lock()
			active++
			if active > maxActive {
				maxActive = active
			}
			concurrencyMu.Unlock()
			defer func() {
				concurrencyMu.Lock()
				active--
				concurrencyMu.Unlock()
			}()
			time.Sleep(75 * time.Millisecond)
		}
		return base.RoundTrip(r)
	})}
	if _, err := scanCloudNodes(context.Background()); err != nil {
		t.Fatal(err)
	}
	if maxActive < 3 {
		t.Fatalf("verification crawl is not meaningfully concurrent: max active folder requests=%d", maxActive)
	}
	if maxActive > 4 {
		t.Fatalf("verification crawl exceeded its concurrency bound: max active folder requests=%d", maxActive)
	}
}

func TestVerificationCrawlCheckpointResumesPendingFolders(t *testing.T) {
	setupDelta(t)
	folder := deltaFolder("folder-a", "root", "Folder A")
	phase := 1
	rootChildrenRequests := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") || strings.Contains(r.URL.Path, "/changes") {
			return responseJSON(200, M{"value": []any{deltaRoot()}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if strings.Contains(r.URL.Path, "/items/root/children") {
			rootChildrenRequests++
			return responseJSON(200, M{"value": []any{folder}}), nil
		}
		if strings.Contains(r.URL.Path, "/items/folder-a/children") {
			if phase == 1 {
				return responseJSON(400, M{"error": M{"message": "folder unavailable"}}), nil
			}
			return responseJSON(200, M{"value": []any{deltaFile("resumed-file", "folder-a", "resumed.jpg", "resumed-hash")}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(cacheFile(""))
	if err != nil {
		t.Fatal(err)
	}
	saved := M{}
	if err := json.Unmarshal(raw, &saved); err != nil {
		t.Fatal(err)
	}
	pending := list(child(saved, "verification"), "pending")
	if len(pending) == 0 {
		t.Fatalf("interrupted verification did not checkpoint a pending folder queue: %s", raw)
	}
	phase = 2
	rootChildrenRequests = 0
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	if rootChildrenRequests != 0 {
		t.Fatalf("checkpointed verification restarted at the root instead of resuming (%d root requests)", rootChildrenRequests)
	}
	if got, _ := match(42, "resumed-hash"); got["status"] != "uploaded" {
		t.Fatalf("checkpointed verification did not resume and publish crawled files: %+v", got)
	}
}

func TestFailedSharedVerificationKeepsPreviouslyKnownFiles(t *testing.T) {
	setupDelta(t)
	shortcut := sharedShortcutFixture()
	sharedFile := deltaFile("shared-file", "remote-root", "shared.jpg", "shared-hash")
	failShared := false
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") || strings.Contains(r.URL.Path, "/changes") {
			return responseJSON(200, M{"value": []any{deltaRoot(), shortcut}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if strings.Contains(r.URL.Path, "/drives/shared-drive/items/remote-root/children") {
			if failShared {
				return responseJSON(403, M{"error": M{"message": "shared folder unavailable"}}), nil
			}
			return responseJSON(200, M{"value": []any{sharedFile}}), nil
		}
		if strings.Contains(r.URL.Path, "/children") {
			return responseJSON(200, M{"value": []any{shortcut}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	if _, err := doScan(context.Background(), M{"mode": "all", "includeShared": true}); err != nil {
		t.Fatal(err)
	}
	cached := loadDelta("")
	cached.Verified = time.Now().Add(-31 * 24 * time.Hour).Format(time.RFC3339)
	if err := saveDelta(cached); err != nil {
		t.Fatal(err)
	}
	failShared = true
	if _, err := doScan(context.Background(), M{"mode": "all", "includeShared": true}); err != nil {
		t.Fatal(err)
	}
	got, _ := match(42, "shared-hash")
	matched := false
	if matches, ok := got["matches"].([]Item); ok {
		for _, item := range matches {
			matched = matched || item.ID == "shared-file"
		}
	}
	if !matched {
		t.Fatalf("failed shared verification discarded previously known files: %+v", got)
	}
}

func TestVerificationFailureKeepsConcurrentFolderQueued(t *testing.T) {
	setupDelta(t)
	folderA := deltaFolder("folder-a", "root", "Folder A")
	folderB := deltaFolder("folder-b", "root", "Folder B")
	releaseA := make(chan struct{})
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot()}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		if strings.HasSuffix(r.URL.Path, "/root") {
			return responseJSON(200, M{"id": "root", "name": "OneDrive"}), nil
		}
		if strings.Contains(r.URL.Path, "/items/root/children") {
			return responseJSON(200, M{"value": []any{folderA, folderB}}), nil
		}
		if strings.Contains(r.URL.Path, "/items/folder-a/children") {
			<-releaseA
			return responseJSON(400, M{"error": M{"message": "concurrent folder unavailable"}}), nil
		}
		if strings.Contains(r.URL.Path, "/items/folder-b/children") {
			close(releaseA)
			return responseJSON(400, M{"error": M{"message": "folder unavailable"}}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	})}
	if _, err := syncDelta(context.Background(), true); err != nil {
		t.Fatal(err)
	}
	saved := loadDelta("")
	if saved.Verification == nil {
		t.Fatal("verification checkpoint missing")
	}
	queued := map[string]bool{}
	for _, task := range saved.Verification.Pending {
		queued[task.ID] = true
	}
	if !queued["folder-a"] || !queued["folder-b"] {
		t.Fatalf("concurrent verification failure lost pending folders: %+v", saved.Verification.Pending)
	}
}

func TestScanReportTopFoldersAndErrorSanitization(t *testing.T) {
	setupDelta(t)
	shared := sharedShortcutFixture()
	vault := M{"id": "vault", "name": "Personal Vault", "parentReference": M{"id": "root"}, "folder": M{}, "specialFolder": M{"name": "vault"}}
	folder := deltaFolder("camera", "root", "Camera")
	file := deltaFile("inside", "camera", "inside.jpg", "hash")
	cache := &deltaCache{
		Drive:     "drive",
		Complete:  true,
		Nodes:     map[string]M{"root": deltaRoot(), "camera": folder, "inside": file, "vault": vault, "shared": shared},
		Orphans:   map[string]orphanRecord{},
		LastError: "GET \"https://graph.microsoft.com/v1.0/me/drive?access_token=secret-value\" failed",
	}
	report := buildScanReport(cache)
	if report.Folders != 1 || report.Files != 1 || report.Photos != 1 {
		t.Fatalf("wrong report totals: %+v", report)
	}
	if len(report.TopFolders) != 1 || report.TopFolders[0].Name != "Camera" || report.TopFolders[0].Folders != 1 || report.TopFolders[0].Files != 1 {
		t.Fatalf("wrong top-level folder counts: %+v", report.TopFolders)
	}
	if strings.Contains(report.LastError, "secret-value") || strings.Contains(report.LastError, "https://") {
		t.Fatalf("report error was not sanitized: %q", report.LastError)
	}
	if len(report.Excluded) != 2 {
		t.Fatalf("vault and shared shortcut were not both listed: %+v", report.Excluded)
	}
}

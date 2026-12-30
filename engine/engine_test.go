package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"
)

type transportFunc func(*http.Request) (*http.Response, error)

func (f transportFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func responseJSON(status int, v any) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(encode(v))), Header: make(http.Header)}
}
func fixture() []Item {
	return []Item{{ID: "a", Name: "renamed.jpg", Path: "one/renamed.jpg", Size: 42, Hash: "same", ETag: "a1"}, {ID: "b", Name: "original.jpg", Path: "two/original.jpg", Size: 42, Hash: "same", ETag: "b1"}}
}
func TestGroupingUsesSizeAndHashNotNames(t *testing.T) {
	files := append(fixture(), Item{ID: "c", Size: 43, Hash: "same"}, Item{ID: "d", Size: 42}, Item{ID: "e", Size: 42})
	groups := groupItems(files)
	if len(groups) != 1 || len(groups[0].Files) != 2 || groups[0].Savings != 42 {
		t.Fatalf("Unexpected groups: %+v", groups)
	}
}
func TestMatchRequiresCompleteIndexAndHandlesMissingHashes(t *testing.T) {
	publishIndexLocked(fixture(), false)
	if got, _ := match(99, ""); got["status"] != "pending" {
		t.Fatal("Incomplete index claimed a missing original")
	}
	if got, _ := match(42, "same"); got["status"] != "uploaded" {
		t.Fatal("An early positive match was hidden")
	}
	publishIndexLocked(fixture(), true)
	for _, tt := range []struct {
		size         int64
		hash, status string
	}{{42, "same", "uploaded"}, {42, "", "hash"}, {42, "different", "missing"}, {99, "", "missing"}} {
		got, err := match(tt.size, tt.hash)
		if err != nil || got["status"] != tt.status {
			t.Fatalf("%+v: %v %v", tt, got, err)
		}
	}
	publishIndexLocked(append(index, Item{ID: "unknown", Size: 42}), true)
	got, _ := match(42, "different")
	if got["status"] != "unknown" {
		t.Fatal("Missing cloud checksum treated as missing upload")
	}
}
func TestIndexStateOperationReportsVersionAndCompletion(t *testing.T) {
	mu.Lock()
	baseline := indexVersion
	publishIndexLocked(fixture(), false)
	mu.Unlock()
	var state M
	if err := json.Unmarshal([]byte(Call("indexState", "{}")), &state); err != nil {
		t.Fatal(err)
	}
	if state["version"] != float64(baseline+1) || state["complete"] != false {
		t.Fatalf("unexpected incomplete index state: %+v", state)
	}
	mu.Lock()
	publishIndexLocked(fixture(), true)
	mu.Unlock()
	if err := json.Unmarshal([]byte(Call("indexState", "{}")), &state); err != nil {
		t.Fatal(err)
	}
	if state["version"] != float64(baseline+2) || state["complete"] != true {
		t.Fatalf("unexpected complete index state: %+v", state)
	}
}
func TestQuickXorOriginalFDAndEncoding(t *testing.T) {
	data, _ := base64.StdEncoding.DecodeString("jRRDVA==")
	f, err := os.CreateTemp(t.TempDir(), "original")
	if err != nil {
		t.Fatal(err)
	}
	f.Write(data)
	f.Seek(0, 0)
	got, err := hashFD(duplicateTestFD(t, f))
	f.Close()
	if err != nil || got != "jaDAEKgAAAAAAAAABAAAAAAAAAA=" {
		t.Fatalf("%s %v", got, err)
	}
	if len(hashHex(bytes.Repeat([]byte{0, 255, 12}, 100000))) != 40 {
		t.Fatal("Wrong hash length")
	}
}
func TestDeleteKeepsCopyAndChecksRevisionBeforeNetwork(t *testing.T) {
	groups := groupItems(fixture())
	reports = map[string]report{"folder": {Groups: groups, Revision: "r"}}
	client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		t.Fatal("Invalid deletion reached network")
		return nil, errors.New("unexpected")
	})}
	for _, m := range []M{{"mode": "folder", "revision": "obsolete", "ids": []any{"a"}}, {"mode": "folder", "revision": "r", "ids": []any{"a", "b"}}, {"mode": "folder", "revision": "r", "ids": []any{"not-listed"}}} {
		if _, err := deleteCopies(context.Background(), m); err == nil {
			t.Fatal("Accepted unsafe selection")
		}
	}
}
func TestChangedKeeperBlocksDelete(t *testing.T) {
	groups := groupItems(fixture())
	reports = map[string]report{"all": {Groups: groups, Revision: "r"}}
	canceled.Store(false)
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "GET" {
			t.Fatal("Changed keeper allowed deletion")
		}
		return responseJSON(200, M{"id": "b", "size": 42, "eTag": "changed", "file": M{"hashes": M{"quickXorHash": "same"}}}), nil
	})}
	result, err := deleteCopies(context.Background(), M{"mode": "all", "revision": "r", "ids": []any{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if result.(M)["error"] == nil {
		t.Fatal("Changed keeper was accepted")
	}
}
func TestDeleteUsesIfMatchAndNeverRetriesUncertainDelete(t *testing.T) {
	files := fixture()
	groups := groupItems(files)
	reports = map[string]report{"all": {Groups: groups, Revision: "r"}}
	canceled.Store(false)
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method == "DELETE" {
			calls++
			if r.Header.Get("If-Match") != "a1" {
				t.Fatal("Delete lacks expected ETag")
			}
			return nil, errors.New("lost response")
		}
		i := files[0]
		if strings.HasSuffix(r.URL.Path, "/b") {
			i = files[1]
		}
		return responseJSON(200, M{"id": i.ID, "size": i.Size, "eTag": i.ETag, "file": M{"hashes": M{"quickXorHash": i.Hash}}}), nil
	})}
	result, err := deleteCopies(context.Background(), M{"mode": "all", "revision": "r", "ids": []any{"a"}})
	if err != nil {
		t.Fatal(err)
	}
	if calls != 1 || result.(M)["error"] == nil || indexComplete {
		t.Fatal("Uncertain deletion was retried or left current index")
	}
	if _, ok := reports["all"]; ok {
		t.Fatal("Obsolete report retained")
	}
}
func TestFailedScanDoesNotPublishPartialIndex(t *testing.T) {
	indexComplete = true
	canceled.Store(false)
	pages := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		pages++
		if pages == 1 {
			return responseJSON(200, M{"value": []any{M{"id": "x", "name": "file", "file": M{}}}, "@odata.nextLink": graphRoot + "/next"}), nil
		}
		return responseJSON(403, M{"error": M{"message": "denied"}}), nil
	})}
	if _, err := doScan(context.Background(), M{"mode": "all"}); err == nil || indexComplete {
		t.Fatal("Published incomplete cloud scan")
	}
}
func TestTrustBoundariesAndUnicode(t *testing.T) {
	for _, u := range []string{"http://graph.microsoft.com/v1.0/me", "https://graph.microsoft.com.evil.test/v1.0/me", "https://user:pass@graph.microsoft.com/v1.0/me", "https://graph.microsoft.com/v2/me"} {
		if allowedGraph(u) {
			t.Fatal(u)
		}
	}
	for _, u := range []string{"https://a.1drv.com/x", "https://a.sharepoint.com/x", "https://graph.microsoft.com/x", "https://my.microsoftpersonalcontent.com/personal/upload"} {
		if !trustedMedia(u) {
			t.Fatal(u)
		}
	}
	for _, u := range []string{"http://a.1drv.com/x", "https://a.1drv.com.evil.test/x", "https://a.1drv.com:123/x", "https://my.microsoftpersonalcontent.com.evil.test/x"} {
		if trustedMedia(u) {
			t.Fatal(u)
		}
	}
	for _, s := range []string{"..", "bad/name", "bad\\name", "trail.", "file?"} {
		if validSegment(s) {
			t.Fatal(s)
		}
	}
	text := "旅行 📷.jpg"
	var m M
	if err := json.Unmarshal([]byte(encode(M{"name": text})), &m); err != nil || m["name"] != text {
		t.Fatal("Unicode changed")
	}
}

func TestUploadStreamsChunksAndRefusesOverwrite(t *testing.T) {
	data := bytes.Repeat([]byte{11}, 5*1024*1024+17)
	hashBytes, _ := hex.DecodeString(hashHex(data))
	expected := base64.StdEncoding.EncodeToString(hashBytes)
	f, err := os.CreateTemp(t.TempDir(), "original")
	if err != nil {
		t.Fatal(err)
	}
	f.Write(data)
	f.Seek(0, 0)
	defer f.Close()
	publishIndexLocked(nil, true)
	canceled.Store(false)
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		if r.Method != "POST" || !strings.Contains(r.URL.Path, "/root:/photo.jpg:/createUploadSession") {
			t.Fatalf("Unexpected Graph request %s %s", r.Method, r.URL.Path)
		}
		var payload M
		json.NewDecoder(r.Body).Decode(&payload)
		if child(payload, "item")["@microsoft.graph.conflictBehavior"] != "fail" {
			t.Fatal("Upload could overwrite existing cloud file")
		}
		return responseJSON(200, M{"uploadUrl": "https://test.1drv.com/upload"}), nil
	})}
	old := uploadClient
	t.Cleanup(func() { uploadClient = old })
	chunks := 0
	uploadClient = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		chunks++
		if r.Header.Get("Authorization") != "" {
			t.Fatal("OAuth header leaked to upload URL")
		}
		body, _ := io.ReadAll(r.Body)
		if chunks == 1 {
			if len(body) != 5*1024*1024 || r.Header.Get("Content-Range") != "bytes 0-5242879/5242897" {
				t.Fatal("Invalid first chunk")
			}
			return responseJSON(202, M{"nextExpectedRanges": []string{"5242880-"}}), nil
		}
		if len(body) != 17 || r.Header.Get("Content-Range") != "bytes 5242880-5242896/5242897" {
			t.Fatal("Invalid final chunk")
		}
		return responseJSON(201, M{"id": "new", "name": "photo.jpg", "size": len(data), "file": M{"hashes": M{"quickXorHash": expected}}}), nil
	})}
	result, err := upload(context.Background(), M{"fd": float64(duplicateTestFD(t, f)), "size": float64(len(data)), "hash": expected, "name": "photo.jpg", "destination": ""})
	if err != nil {
		t.Fatal(err)
	}
	matched, err := match(int64(len(data)), expected)
	if err != nil || matched["status"] != "uploaded" {
		t.Fatal("Next upload cannot see the completed file")
	}
	if chunks != 2 || result.(M)["status"] != "uploaded" {
		t.Fatalf("%+v", result)
	}
}

func TestRcloneOAuthStartsWithoutClientIDSetup(t *testing.T) {
	client = nil
	initialized = false
	if err := Initialize(t.TempDir(), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := startLogin(); err != nil {
		t.Fatal(err)
	}
	auth := ""
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		mu.Lock()
		auth, _ = login["url"].(string)
		status := login["status"]
		failure := login["error"]
		mu.Unlock()
		if status == "error" {
			t.Fatalf("OAuth did not start: %v", failure)
		}
		if auth != "" {
			break
		}
	}
	if !strings.HasPrefix(auth, "http://127.0.0.1:53682/") && !strings.HasPrefix(auth, "http://localhost:53682/") {
		t.Fatalf("No native Rclone OAuth URL: %q", auth)
	}
	Call("cancel", "{}")
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(50 * time.Millisecond) {
		mu.Lock()
		running := login["status"] == "running"
		mu.Unlock()
		if !running {
			return
		}
	}
	t.Fatal("OAuth did not stop after cancellation")
}

func TestUploadFolderLookupIsScopedToBatch(t *testing.T) {
	old := client
	t.Cleanup(func() { client = old; Call("resetCancel", "{}") })
	Call("resetCancel", "{}")
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if r.Method != "GET" {
			t.Fatal("Unexpected folder creation")
		}
		return responseJSON(200, M{"value": []M{{"name": "Trip", "folder": M{}, "id": "destination"}}}), nil
	})}
	for i := 0; i < 3; i++ {
		if i == 2 {
			Call("resetCancel", "{}")
		}
		id, err := ensureFolder(context.Background(), "", "Trip")
		if err != nil || id != "destination" {
			t.Fatal(id, err)
		}
	}
	if calls != 2 {
		t.Fatalf("Expected one lookup per batch, got %d", calls)
	}
}

func TestTransportErrorRetriesIdempotentGet(t *testing.T) {
	setupDelta(t)
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("connection reset")
		}
		return responseJSON(200, M{"value": []any{deltaRoot()}, "@odata.deltaLink": graphRoot + "/changes"}), nil
	})}
	if _, err := syncDelta(context.Background(), false); err != nil {
		t.Fatalf("scan aborted after %d request(s): %v", calls, err)
	}
	if calls != 2 {
		t.Fatalf("idempotent scan request was not retried exactly once: %d calls", calls)
	}
}

func TestGatewayErrorRetriesIdempotentGet(t *testing.T) {
	setupDelta(t)
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return responseJSON(502, M{}), nil
		}
		return responseJSON(200, M{"value": []any{deltaRoot()}, "@odata.deltaLink": graphRoot + "/changes"}), nil
	})}
	if _, err := syncDelta(context.Background(), false); err != nil {
		t.Fatalf("scan aborted on 502: %v", err)
	}
	if calls != 2 {
		t.Fatalf("502 scan request was not retried exactly once: %d calls", calls)
	}
}

func TestReadOnlyBatchRetriesTransportError(t *testing.T) {
	calls := 0
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		calls++
		if calls == 1 {
			return nil, errors.New("connection reset")
		}
		return responseJSON(200, M{"responses": []any{}}), nil
	})}
	_, err := graph(context.Background(), "POST", graphRoot+"/$batch", M{"requests": []any{M{"id": "1", "method": "GET", "url": "/me/drive"}}}, nil)
	if err != nil {
		t.Fatalf("read-only batch aborted after a transport error: %v", err)
	}
	if calls != 2 {
		t.Fatalf("read-only batch was not retried exactly once: %d calls", calls)
	}
}

func TestUnsafeGraphMethodsAreNeverRetried(t *testing.T) {
	for _, tt := range []struct {
		method, u string
		body      any
	}{
		{"DELETE", graphRoot + "/drives/d/items/i", nil},
		{"POST", graphRoot + "/drives/d/root/children", M{"name": "new"}},
		{"POST", graphRoot + "/$batch", M{"requests": []any{M{"id": "1", "method": "DELETE", "url": "/drives/d/items/i"}}}},
	} {
		calls := 0
		client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
			calls++
			return nil, errors.New("lost response")
		})}
		_, err := graph(context.Background(), tt.method, tt.u, tt.body, nil)
		if err == nil {
			t.Fatal("transport error unexpectedly succeeded")
		}
		if calls != 1 {
			t.Fatalf("%s %s was retried after an uncertain response: %d calls", tt.method, tt.u, calls)
		}
	}
}

func TestSha1OnlyCloudFileCanMatchAfterSecondaryHash(t *testing.T) {
	publishIndexLocked([]Item{{ID: "sha", Size: 42, SHA1: "abc"}}, true)
	got, err := match(42, "phone-quickxor")
	if err != nil {
		t.Fatal(err)
	}
	if got["status"] != "sha1" {
		t.Fatalf("SHA-1-only same-size cloud file did not request a secondary hash: %+v", got)
	}
	result := Call("match", `{"size":42,"hash":"abc","hashType":"sha1"}`)
	if !strings.Contains(result, `"status":"uploaded"`) {
		t.Fatalf("correct SHA-1 did not match: %s", result)
	}
	result = Call("match", `{"size":42,"hash":"def","hashType":"sha1"}`)
	if !strings.Contains(result, `"status":"missing"`) {
		t.Fatalf("wrong SHA-1 did not remain missing: %s", result)
	}
}

func TestPossibleMatchUsesSameNameWithDimensionsOrCaptureTime(t *testing.T) {
	taken := time.Date(2024, 5, 6, 7, 8, 9, 0, time.UTC)
	publishIndexLocked([]Item{
		{ID: "dimensions", Name: "photo.jpg", Size: 90, Hash: "different", Path: "Backup/photo.jpg", Width: 4000, Height: 3000},
		{ID: "capture", Name: "clip.mp4", Size: 90, Hash: "different", Path: "Backup/clip.mp4", Taken: taken.Format(time.RFC3339)},
	}, true)
	body := fmt.Sprintf(`{"files":[{"size":42,"hash":"phone","hashType":"quickxor","name":"photo.jpg","width":4000,"height":3000},{"size":42,"hash":"phone","hashType":"quickxor","name":"clip.mp4","taken":%d}]}`, taken.UnixMilli())
	result := Call("matchBatch", body)
	if !strings.Contains(result, `"status":"possible"`) || !strings.Contains(result, "Backup/photo.jpg") || !strings.Contains(result, "Backup/clip.mp4") {
		t.Fatalf("same-name capture/dimension copies were not possible matches: %s", result)
	}
	if strings.Contains(result, `"status":"uploaded"`) {
		t.Fatalf("possible matches must never count as exact backups: %s", result)
	}
}

func TestPossibleMatchRequiresSameName(t *testing.T) {
	publishIndexLocked([]Item{{ID: "other", Name: "other.jpg", Size: 90, Hash: "different", Width: 4000, Height: 3000}}, true)
	body := `{"files":[{"size":42,"hash":"phone","hashType":"quickxor","name":"photo.jpg","width":4000,"height":3000}]}`
	result := Call("matchBatch", body)
	if strings.Contains(result, `"status":"possible"`) {
		t.Fatalf("dimensions alone without the same name became a possible match: %s", result)
	}
}

func TestMatchReportsSameNameCountForRedactedSizeFallback(t *testing.T) {
	publishIndexLocked([]Item{{ID: "stripped", Name: "photo.jpg", Size: 90, Hash: "different", Width: 4000, Height: 3000}}, true)
	result := Call("match", `{"size":100,"hash":"phone","hashType":"quickxor","name":"photo.jpg","width":4000,"height":3000}`)
	if !strings.Contains(result, `"sameName":1`) {
		t.Fatalf("same-name candidate count missing for redacted-size fallback: %s", result)
	}
}

func TestSharedCloudPreviewUsesItemDrive(t *testing.T) {
	requested := ""
	client = &http.Client{Transport: transportFunc(func(req *http.Request) (*http.Response, error) {
		requested = req.URL.Path
		return responseJSON(200, M{"id": "shared-item", "name": "clip.mp4", "file": M{"mimeType": "video/mp4"}, "@microsoft.graph.downloadUrl": "https://tenant.sharepoint.com/download", "webUrl": "https://tenant.sharepoint.com/view"}), nil
	})}
	result := Call("preview", `{"id":"shared-item","driveId":"shared-drive"}`)
	if requested != "/v1.0/drives/shared-drive/items/shared-item" || !strings.Contains(result, "clip.mp4") {
		t.Fatalf("shared preview used %s and returned %s", requested, result)
	}
}

func TestHashOperationCanComputeSha1(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "original")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("abc")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(0, 0); err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	result := Call("hash", fmt.Sprintf(`{"fd":%d,"algorithm":"sha1"}`, duplicateTestFD(t, f)))
	if !strings.Contains(result, "a9993e364706816aba3e25717850c26c9cd0d89d") || !strings.Contains(result, `"size":3`) {
		t.Fatalf("SHA-1 hash operation returned %s", result)
	}
}

func TestPhoneDeletionVerificationUsesMatchingSha1Algorithm(t *testing.T) {
	publishIndexLocked([]Item{{ID: "sha", Size: 42, SHA1: "abc", ETag: "e"}}, true)
	client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return responseJSON(200, M{"id": "sha", "size": 42, "file": M{"hashes": M{"sha1Hash": "abc"}}}), nil
	})}
	if !strings.Contains(Call("verifyMatch", `{"size":42,"hash":"abc","hashType":"sha1"}`), `"verified":true`) {
		t.Fatal("fresh SHA-1 cloud original could not be verified")
	}
	if strings.Contains(Call("verifyMatch", `{"size":42,"hash":"abc"}`), `"verified":true`) {
		t.Fatal("SHA-1 was accepted as a QuickXor hash")
	}
}

func TestPhoneDeletionVerificationUsesSharedItemDrive(t *testing.T) {
	publishIndexLocked([]Item{{ID: "shared-file", DriveID: "shared-drive", Shared: true, Size: 42, Hash: "same", ETag: "e"}}, true)
	requested := ""
	client = &http.Client{Transport: transportFunc(func(r *http.Request) (*http.Response, error) {
		requested = r.URL.Path
		return responseJSON(200, M{"id": "shared-file", "size": 42, "file": M{"hashes": M{"quickXorHash": "same"}}}), nil
	})}
	if !strings.Contains(Call("verifyMatch", `{"size":42,"hash":"same"}`), `"verified":true`) {
		t.Fatal("fresh shared cloud original could not be verified")
	}
	if !strings.Contains(requested, "/drives/shared-drive/items/shared-file") {
		t.Fatalf("verification used the personal drive for a shared item: %s", requested)
	}
}

func TestSharedShortcutsAreNotUploadDestinations(t *testing.T) {
	client = &http.Client{Transport: transportFunc(func(*http.Request) (*http.Response, error) {
		return responseJSON(200, M{"value": []any{
			M{"id": "normal", "name": "Camera backup", "folder": M{}},
			sharedShortcutFixture(),
		}}), nil
	})}
	result := Call("folders", `{}`)
	if strings.Contains(result, "Family Photos") || !strings.Contains(result, "Camera backup") {
		t.Fatalf("shared shortcut upload destination filtering failed: %s", result)
	}
}

func TestMergeDeltaPreservesSHA1OnUnchangedContent(t *testing.T) {
	old := M{"id": "sha", "eTag": "same", "size": float64(10), "file": M{"hashes": M{"sha1Hash": "abc123"}}}
	change := M{"id": "sha", "eTag": "same", "size": float64(10), "file": M{"mimeType": "image/jpeg"}}
	merged := mergeDelta(old, change)
	if got := str(child(child(merged, "file"), "hashes"), "sha1Hash"); got != "abc123" {
		t.Fatalf("unchanged SHA-1 checksum was dropped: %#v", merged)
	}
}

func TestMergeDeltaUnionsChecksumAlgorithmsOnUnchangedContent(t *testing.T) {
	old := M{"id": "sha", "eTag": "same", "size": float64(10), "file": M{"hashes": M{"sha1Hash": "abc123"}}}
	change := M{"id": "sha", "eTag": "same", "size": float64(10), "file": M{"hashes": M{"quickXorHash": "qx"}}}
	hashes := child(child(mergeDelta(old, change), "file"), "hashes")
	if str(hashes, "quickXorHash") != "qx" || str(hashes, "sha1Hash") != "abc123" {
		t.Fatalf("checksum algorithms were not unioned: %#v", hashes)
	}
}

func TestMissingChecksumsSkipDeletedVaultAndSharedShortcutPlaceholders(t *testing.T) {
	nodes := map[string]M{
		"deleted": {"size": float64(1), "file": M{}, "deleted": M{}},
		"vault":   {"size": float64(1), "file": M{}, "specialFolder": M{"name": "vault"}},
		"shared":  {"size": float64(1), "file": M{}, "remoteItem": M{"id": "target"}},
		"normal":  {"size": float64(1), "file": M{}},
	}
	requests := missingChecksumIDs(nodes)
	if len(requests) != 1 || requests[0].Key != "normal" {
		t.Fatalf("checksum repair selected ineligible items: %#v", requests)
	}
}

func TestValidateDeltaIgnoresDisabledSharedNodes(t *testing.T) {
	nodes := map[string]M{"sharedfile": {"id": "file", "name": "shared.jpg", "cacheDrive": "shared-drive", "file": M{}, "parentReference": M{"id": "missing-parent"}}}
	if err := validateDelta(nodes, map[string]orphanRecord{}, false); err != nil {
		t.Fatalf("disabled shared data blocked the personal scan: %v", err)
	}
	if err := validateDelta(nodes, map[string]orphanRecord{}, true); err == nil {
		t.Fatal("enabled shared data with a missing parent validated")
	}
}

func TestScanReportCountsAndExcludedNames(t *testing.T) {
	setupDelta(t)
	shared := sharedShortcutFixture()
	vault := M{"id": "vault", "name": "Personal Vault", "parentReference": M{"id": "root"}, "folder": M{}, "specialFolder": M{"name": "vault"}}
	file := deltaFile("a", "root", "a.jpg", "hash")
	video := deltaFile("v", "root", "v.mp4", "video-hash")
	video["file"].(map[string]any)["mimeType"] = "video/mp4"
	noChecksum := deltaFile("n", "root", "n.jpg", "")
	delete(noChecksum["file"].(map[string]any), "hashes")
	client = &http.Client{Transport: verificationTransport(transportFunc(func(r *http.Request) (*http.Response, error) {
		if strings.Contains(r.URL.Path, "/delta") {
			return responseJSON(200, M{"value": []any{deltaRoot(), shared, vault, file, video, noChecksum}, "@odata.deltaLink": graphRoot + "/changes"}), nil
		}
		return nil, fmt.Errorf("unexpected request %s", r.URL.Path)
	}), shared, vault, file, video, noChecksum)}
	if _, err := doScan(context.Background(), M{"mode": "all"}); err != nil {
		t.Fatal(err)
	}
	result := Call("scanReport", `{}`)
	for _, wanted := range []string{`"files":3`, `"photos":2`, `"videos":1`, `"noChecksum":1`, "Family Photos", "Personal Vault"} {
		if !strings.Contains(result, wanted) {
			t.Fatalf("scan report missing %s: %s", wanted, result)
		}
	}
	if strings.Contains(result, "webUrl") || strings.Contains(result, "downloadUrl") || strings.Contains(result, "token") {
		t.Fatalf("scan report exposed cloud URLs or tokens: %s", result)
	}
}

func TestExplainMatchListsSameSizeAndSameName(t *testing.T) {
	publishIndexLocked([]Item{
		{ID: "same-size", Name: "other.jpg", Size: 42, Hash: "different", Path: "Camera/other.jpg"},
		{ID: "same-name", Name: "photo.jpg", Size: 99, Hash: "other", Path: "Backup/photo.jpg"},
	}, true)
	result := Call("explainMatch", `{"name":"photo.jpg","size":42,"hash":"local","hashType":"quickxor"}`)
	for _, wanted := range []string{"Camera/other.jpg", "Backup/photo.jpg", `"sameSize":1`, `"scanComplete":true`} {
		if !strings.Contains(result, wanted) {
			t.Fatalf("match explanation missing %s: %s", wanted, result)
		}
	}
}

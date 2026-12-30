package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/rclone/rclone/fs/config"
)

type graphError struct {
	Status  int
	Message string
}

func (e *graphError) Error() string { return fmt.Sprintf("Microsoft (%d): %s", e.Status, e.Message) }

type orphanRecord struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	ParentID string `json:"parentId"`
	Reason   string `json:"reason"`
}

type deltaCache struct {
	Drive    string                  `json:"drive"`
	Nodes    map[string]M            `json:"nodes"`
	Next     string                  `json:"next"`
	Delta    string                  `json:"delta"`
	Complete bool                    `json:"complete"`
	Updated  string                  `json:"updated"`
	Verified string                  `json:"verified"`
	Orphans  map[string]orphanRecord `json:"orphans,omitempty"`
}

var cacheDir string
var scanInfo = M{"phase": "idle", "files": 0, "pages": 0, "version": 0}
var indexBySize = map[int64][]Item{}
var indexVersion int64
var activeScanCancel context.CancelFunc

const verificationInterval = 30 * 24 * time.Hour

func verificationDue(c *deltaCache) bool {
	if c.Verified == "" {
		return true
	}
	at, err := time.Parse(time.RFC3339, c.Verified)
	return err != nil || time.Since(at) >= verificationInterval
}
func skippedScanNode(m M) bool {
	if _, deleted := m["deleted"]; deleted {
		return true
	}
	if _, remote := m["remoteItem"]; remote {
		return true
	}
	special := str(child(m, "specialFolder"), "name")
	return strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault")
}
func scanCloudNodes(ctx context.Context) (map[string]M, error) {
	root, err := graph(ctx, "GET", rootURL("")+"?$select=id,name", nil, nil)
	if err != nil {
		return nil, err
	}
	rootID := str(root, "id")
	if rootID == "" {
		return nil, errors.New("OneDrive did not identify the root folder")
	}
	root["root"] = M{}
	nodes := map[string]M{rootID: root}
	files := 0
	folders := 0
	visiting := map[string]bool{}
	var visit func(string) error
	visit = func(id string) error {
		if visiting[id] {
			return errors.New("OneDrive returned a recursive folder reference")
		}
		visiting[id] = true
		defer delete(visiting, id)
		entries, err := children(ctx, id)
		if err != nil {
			return err
		}
		folders++
		for _, m := range entries {
			if canceled.Load() {
				return errors.New("Scan paused; continue comparison to resume saved progress")
			}
			if skippedScanNode(m) {
				continue
			}
			childID := str(m, "id")
			if childID == "" {
				return errors.New("OneDrive returned an item without an ID")
			}
			parent := child(m, "parentReference")
			if str(parent, "id") == "" {
				parent["id"] = id
				m["parentReference"] = parent
			}
			nodes[childID] = m
			if _, file := m["file"]; file {
				files++
			}
			if _, folder := m["folder"]; folder {
				if err := visit(childID); err != nil {
					return err
				}
			}
		}
		mu.Lock()
		scanInfo["verifyFiles"] = files
		scanInfo["verifyFolders"] = folders
		scanInfo["version"] = indexVersion
		mu.Unlock()
		return nil
	}
	if err := visit(rootID); err != nil {
		return nil, err
	}
	return nodes, nil
}
func missingChecksumIDs(nodes map[string]M) []string {
	ids := []string{}
	for id, m := range nodes {
		if _, file := m["file"]; !file || num(m, "size") <= 0 {
			continue
		}
		if str(child(child(m, "file"), "hashes"), "quickXorHash") == "" {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}
func batchGetItems(ctx context.Context, ids []string) ([]M, error) {
	drive := url.PathEscape(config.GetValue("phone", "drive_id"))
	selected := url.QueryEscape("id,name,size,file,parentReference,eTag,lastModifiedDateTime,webUrl,image,video,photo")
	pending := append([]string(nil), ids...)
	items := []M{}
	for round := 0; round < 4 && len(pending) > 0; round++ {
		requests := make([]any, 0, len(pending))
		requestToItem := map[string]string{}
		for i, id := range pending {
			requestID := strconv.Itoa(i + 1)
			requestToItem[requestID] = id
			requests = append(requests, M{"id": requestID, "method": "GET", "url": "/drives/" + drive + "/items/" + url.PathEscape(id) + "?$select=" + selected})
		}
		answer, err := graph(ctx, "POST", graphRoot+"/$batch", M{"requests": requests}, nil)
		if err != nil {
			return items, err
		}
		next := []string{}
		queued := map[string]bool{}
		answered := map[string]bool{}
		delay := graphBackoff(round)
		for _, v := range list(answer, "responses") {
			response, ok := v.(map[string]any)
			if !ok {
				continue
			}
			itemID := requestToItem[str(response, "id")]
			if itemID == "" {
				continue
			}
			answered[itemID] = true
			status := int(num(response, "status"))
			if status == 200 {
				body := child(response, "body")
				if str(body, "id") != "" {
					items = append(items, body)
				}
				continue
			}
			if retryableGraphStatus(status) {
				if !queued[itemID] {
					next = append(next, itemID)
					queued[itemID] = true
				}
				headers := child(response, "headers")
				retryAfter := str(headers, "Retry-After")
				if retryAfter == "" {
					retryAfter = str(headers, "retry-after")
				}
				if seconds, _ := strconv.Atoi(retryAfter); seconds >= 1 {
					if seconds > 60 {
						seconds = 60
					}
					if d := time.Duration(seconds) * time.Second; d > delay {
						delay = d
					}
				}
			}
		}
		for _, id := range pending {
			if !answered[id] && !queued[id] {
				next = append(next, id)
				queued[id] = true
			}
		}
		pending = next
		if len(pending) == 0 {
			break
		}
		if round < 3 {
			if err := waitForGraphRetry(ctx, delay); err != nil {
				return items, err
			}
		}
	}
	if len(pending) > 0 {
		return items, fmt.Errorf("%d checksum metadata requests were throttled or unavailable", len(pending))
	}
	return items, nil
}
func repairMissingHashes(ctx context.Context, c *deltaCache) error {
	ids := missingChecksumIDs(c.Nodes)
	if len(ids) == 0 {
		return nil
	}
	var firstErr error
	for start := 0; start < len(ids); start += 20 {
		if canceled.Load() {
			return errors.New("Scan paused; continue comparison to resume saved progress")
		}
		end := min(start+20, len(ids))
		items, err := batchGetItems(ctx, ids[start:end])
		for _, item := range items {
			id := str(item, "id")
			if id != "" {
				c.Nodes[id] = mergeDelta(c.Nodes[id], item)
			}
		}
		if err != nil && firstErr == nil {
			firstErr = err
		}
		mu.Lock()
		scanInfo["repairFiles"] = end
		scanInfo["repairTotal"] = len(ids)
		mu.Unlock()
	}
	return firstErr
}

func publishIndexLocked(items []Item, complete bool) {
	index = items
	indexComplete = complete
	indexBySize = make(map[int64][]Item)
	for _, i := range items {
		indexBySize[i.Size] = append(indexBySize[i.Size], i)
	}
	indexVersion++
}
func cacheFile(drive string) string {
	sum := sha256.Sum256([]byte(drive))
	return filepath.Join(cacheDir, "cloud-"+hex.EncodeToString(sum[:8])+".json")
}
func loadDelta(drive string) *deltaCache {
	c := &deltaCache{Drive: drive, Nodes: map[string]M{}}
	if cacheDir != "" {
		if raw, e := os.ReadFile(cacheFile(drive)); e == nil {
			var saved deltaCache
			if json.Unmarshal(raw, &saved) == nil && saved.Drive == drive && saved.Nodes != nil && (saved.Next == "" || allowedGraph(saved.Next)) && (saved.Delta == "" || allowedGraph(saved.Delta)) {
				c = &saved
			}
		}
	}
	return c
}
func saveDelta(c *deltaCache) error {
	if cacheDir == "" {
		return nil
	}
	raw, e := json.Marshal(c)
	if e != nil {
		return e
	}
	file := cacheFile(c.Drive)
	if e = os.WriteFile(file+".tmp", raw, 0600); e != nil {
		return e
	}
	return os.Rename(file+".tmp", file)
}
func mergeDelta(old, change M) M {
	if old == nil {
		old = M{}
	}
	// An omitted hash on changed content must not retain an earlier checksum.
	if f, ok := change["file"].(map[string]any); ok {
		copyFile := M{}
		for k, v := range f {
			copyFile[k] = v
		}
		oldHashes := child(child(old, "file"), "hashes")
		unchanged := str(change, "eTag") != "" && str(change, "eTag") == str(old, "eTag") && num(change, "size") == num(old, "size")
		if unchanged && str(child(copyFile, "hashes"), "quickXorHash") == "" && str(oldHashes, "quickXorHash") != "" {
			copyFile["hashes"] = oldHashes
		}
		old["file"] = copyFile
	} else if etag := str(change, "eTag"); etag != "" && etag != str(old, "eTag") {
		if f, ok := old["file"].(map[string]any); ok {
			delete(f, "hashes")
		}
	}
	for k, v := range change {
		if k != "file" {
			old[k] = v
		}
	}
	if _, deleted := change["deleted"]; !deleted {
		delete(old, "deleted")
	}
	return old
}
func deltaItems(nodes map[string]M, orphans map[string]orphanRecord) []Item {
	paths := map[string]string{}
	valid := map[string]bool{}
	visiting := map[string]bool{}
	var resolve func(string) (string, bool)
	resolve = func(id string) (string, bool) {
		if p, known := paths[id]; known {
			return p, valid[id]
		}
		m, exists := nodes[id]
		if !exists || visiting[id] {
			return "", false
		}
		visiting[id] = true
		defer delete(visiting, id)
		if _, gone := m["deleted"]; gone {
			paths[id] = ""
			return "", false
		}
		if _, remote := m["remoteItem"]; remote {
			paths[id] = ""
			return "", false
		}
		special := str(child(m, "specialFolder"), "name")
		if strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault") {
			paths[id] = ""
			return "", false
		}
		if _, root := m["root"]; root {
			paths[id] = ""
			valid[id] = true
			return "", true
		}
		parent := str(child(m, "parentReference"), "id")
		base, ok := resolve(parent)
		name := str(m, "name")
		if !ok || name == "" {
			return "", false
		}
		p := name
		if base != "" {
			p = base + "/" + name
		}
		paths[id] = p
		valid[id] = true
		return p, true
	}
	items := make([]Item, 0, len(nodes))
	for id, m := range nodes {
		if _, file := m["file"]; !file {
			continue
		}
		if _, orphan := orphans[id]; orphan {
			item := toItem(m, str(m, "name"))
			item.Unresolved = true
			items = append(items, item)
			continue
		}
		if p, ok := resolve(id); ok {
			items = append(items, toItem(m, p))
		}
	}
	return items
}
func missingParentInChain(nodes map[string]M, id string) (string, bool) {
	seen := map[string]bool{}
	cursor := id
	for {
		node, exists := nodes[cursor]
		if !exists {
			return cursor, true
		}
		if seen[cursor] {
			return "", false
		}
		seen[cursor] = true
		if _, deleted := node["deleted"]; deleted {
			return "", false
		}
		if _, remote := node["remoteItem"]; remote {
			return "", false
		}
		special := str(child(node, "specialFolder"), "name")
		if strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault") {
			return "", false
		}
		if _, root := node["root"]; root {
			return "", false
		}
		parent := str(child(node, "parentReference"), "id")
		if parent == "" {
			return "", false
		}
		cursor = parent
	}
}
func unresolvedDeltaParent(nodes map[string]M, skip map[string]bool) (string, string) {
	ids := make([]string, 0, len(nodes))
	for id, m := range nodes {
		if _, file := m["file"]; file {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	for _, id := range ids {
		if skip[id] {
			continue
		}
		if parent, missing := missingParentInChain(nodes, id); missing {
			return id, parent
		}
	}
	return "", ""
}
func orphanReason(err error) string {
	var ge *graphError
	if errors.As(err, &ge) {
		return fmt.Sprintf("Parent folder unavailable (HTTP %d)", ge.Status)
	}
	return "Parent folder could not be read"
}
func repairDeltaParents(ctx context.Context, c *deltaCache) error {
	if c.Orphans == nil {
		c.Orphans = map[string]orphanRecord{}
	}
	for id := range c.Orphans {
		if _, missing := missingParentInChain(c.Nodes, id); !missing {
			delete(c.Orphans, id)
		}
	}
	selected := url.QueryEscape("id,name,size,file,folder,parentReference,remoteItem,specialFolder,eTag,lastModifiedDateTime,webUrl,image,video,photo")
	skip := map[string]bool{}
	failed := map[string]error{}
	for steps := 0; steps < 2*len(c.Nodes)+20; steps++ {
		fileID, parentID := unresolvedDeltaParent(c.Nodes, skip)
		if fileID == "" {
			return nil
		}
		if canceled.Load() {
			return errors.New("Scan paused; continue comparison to resume saved progress")
		}
		err, knownFailure := failed[parentID]
		if !knownFailure {
			var parent M
			parent, err = graph(ctx, "GET", itemURL(parentID)+"?$select="+selected, nil, nil)
			if err == nil && str(parent, "id") == "" {
				err = errors.New("OneDrive returned an incomplete parent record")
			}
			if err == nil {
				c.Nodes[parentID] = mergeDelta(c.Nodes[parentID], parent)
				delete(c.Orphans, fileID)
				continue
			}
			failed[parentID] = err
		}
		file := c.Nodes[fileID]
		name := str(file, "name")
		if name == "" {
			name = fileID
		}
		c.Orphans[fileID] = orphanRecord{ID: fileID, Name: name, ParentID: parentID, Reason: orphanReason(err)}
		skip[fileID] = true
	}
	return errors.New("OneDrive returned too many unresolved parent folders")
}
func validateDelta(nodes map[string]M, orphans map[string]orphanRecord) error {
	for id, m := range nodes {
		if _, file := m["file"]; !file {
			continue
		}
		if _, orphan := orphans[id]; orphan {
			continue
		}
		seen := map[string]bool{}
		cursor := id
		for {
			node, exists := nodes[cursor]
			if !exists || seen[cursor] {
				return errors.New("OneDrive has unresolved parent folders. Continue scanning before classifying missing originals")
			}
			seen[cursor] = true
			if _, deleted := node["deleted"]; deleted {
				break
			}
			if _, remote := node["remoteItem"]; remote {
				break
			}
			special := str(child(node, "specialFolder"), "name")
			if strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault") {
				break
			}
			if _, root := node["root"]; root {
				break
			}
			if str(node, "name") == "" {
				return errors.New("OneDrive returned an incomplete file record")
			}
			cursor = str(child(node, "parentReference"), "id")
		}
	}
	return nil
}
func syncDelta(ctx context.Context, verify bool) ([]Item, error) {
	drive := config.GetValue("phone", "drive_id")
	c := loadDelta(drive)
	if c.Next == "" && !c.Complete {
		c.Nodes = map[string]M{}
		c.Orphans = map[string]orphanRecord{}
	}
	resuming := c.Next != ""
	incremental := !resuming && c.Complete && c.Delta != ""
	mu.Lock()
	publishIndexLocked(deltaItems(c.Nodes, c.Orphans), false)
	scanInfo = M{"phase": "indexing", "files": len(index), "pages": 0, "cached": len(index), "resuming": resuming, "incremental": incremental, "version": indexVersion}
	mu.Unlock()
	firstURL := rootURL("") + "/delta?$top=500&$select=" + url.QueryEscape("id,name,size,file,folder,root,parentReference,deleted,remoteItem,specialFolder,eTag,lastModifiedDateTime,webUrl,image,video,photo")
	u := c.Next
	if u == "" {
		if incremental {
			u = c.Delta
		} else {
			u = firstURL
		}
	}
	startedFromSavedLink := resuming || incremental
	c.Complete = false
	c.Next = u
	lastSave := time.Now()
	pages := 0
	restarted := false
	checkpoint := func() error { return saveDelta(c) }
	fail := func(err error) ([]Item, error) {
		saveErr := checkpoint()
		mu.Lock()
		scanInfo["phase"] = "paused"
		scanInfo["error"] = err.Error()
		scanInfo["saved"] = saveErr == nil
		mu.Unlock()
		if saveErr != nil {
			return nil, fmt.Errorf("%v; checkpoint could not be saved: %v", err, saveErr)
		}
		return nil, err
	}
	for u != "" {
		if canceled.Load() {
			return fail(errors.New("Scan paused; continue comparison to resume saved progress"))
		}
		page, e := graph(ctx, "GET", u, nil, nil)
		if e != nil {
			var ge *graphError
			if errors.As(e, &ge) && !restarted && (ge.Status == 410 || (startedFromSavedLink && pages == 0 && (ge.Status == 400 || ge.Status == 404))) {
				c = &deltaCache{Drive: drive, Nodes: map[string]M{}, Next: firstURL}
				u = firstURL
				restarted = true
				mu.Lock()
				publishIndexLocked(nil, false)
				scanInfo["phase"] = "rebuilding"
				scanInfo["version"] = indexVersion
				mu.Unlock()
				continue
			}
			return fail(e)
		}
		for _, v := range list(page, "value") {
			m, ok := v.(map[string]any)
			if !ok || str(m, "id") == "" {
				continue
			}
			id := str(m, "id")
			c.Nodes[id] = mergeDelta(c.Nodes[id], m)
		}
		hasRoot := false
		for _, node := range c.Nodes {
			if _, ok := node["root"]; ok {
				hasRoot = true
				break
			}
		}
		if !hasRoot {
			root, e := graph(ctx, "GET", rootURL("")+"?$select=id,name", nil, nil)
			if e != nil {
				return fail(e)
			}
			id := str(root, "id")
			if id == "" {
				return fail(errors.New("OneDrive did not identify the root folder"))
			}
			root["root"] = M{}
			c.Nodes[id] = root
		}
		next, delta := str(page, "@odata.nextLink"), str(page, "@odata.deltaLink")
		if next != "" && !allowedGraph(next) || delta != "" && !allowedGraph(delta) {
			return fail(errors.New("Microsoft returned an unsupported continuation URL"))
		}
		if next == "" && delta == "" {
			return fail(errors.New("Microsoft did not confirm that the cloud index is complete"))
		}
		items := deltaItems(c.Nodes, c.Orphans)
		pages++
		done := next == ""
		c.Next = next
		if done {
			c.Delta = delta
			c.Complete = true
			c.Updated = time.Now().Format(time.RFC3339)
			mu.Lock()
			publishIndexLocked(items, false)
			scanInfo["files"] = len(items)
			scanInfo["pages"] = pages
			scanInfo["version"] = indexVersion
			scanInfo["saved"] = true
			mu.Unlock()
			if verify && verificationDue(c) {
				if e := checkpoint(); e != nil {
					return fail(fmt.Errorf("Cloud progress could not be saved: %v", e))
				}
				mu.Lock()
				scanInfo["phase"] = "verifying"
				scanInfo["verifyFiles"] = 0
				scanInfo["verifyFolders"] = 0
				scanInfo["repairFiles"] = 0
				scanInfo["repairTotal"] = 0
				mu.Unlock()
				verifiedNodes, verifyErr := scanCloudNodes(ctx)
				if verifyErr != nil {
					if canceled.Load() {
						return fail(fmt.Errorf("OneDrive folder verification could not finish: %v", verifyErr))
					}
					// The delta feed is already a complete recursive enumeration, so a
					// failed verification pass must not hold back scan completion. The
					// unchanged Verified timestamp retries the crawl on a later scan.
					mu.Lock()
					scanInfo["verifyError"] = verifyErr.Error()
					mu.Unlock()
				} else {
					reconciled := make(map[string]M, len(verifiedNodes))
					for id, node := range verifiedNodes {
						reconciled[id] = mergeDelta(c.Nodes[id], node)
					}
					c.Nodes = reconciled
					c.Verified = time.Now().Format(time.RFC3339)
					mu.Lock()
					delete(scanInfo, "verifyError")
					mu.Unlock()
					if e := checkpoint(); e != nil {
						return fail(fmt.Errorf("Verified cloud progress could not be saved: %v", e))
					}
				}
			}
			if verify {
				repairErr := repairMissingHashes(ctx, c)
				if canceled.Load() {
					return fail(errors.New("Scan paused; continue comparison to resume saved progress"))
				}
				mu.Lock()
				if repairErr != nil {
					scanInfo["repairError"] = repairErr.Error()
				} else {
					delete(scanInfo, "repairError")
				}
				mu.Unlock()
			}
			if e := repairDeltaParents(ctx, c); e != nil {
				return fail(e)
			}
			if e := validateDelta(c.Nodes, c.Orphans); e != nil {
				return fail(e)
			}
			items = deltaItems(c.Nodes, c.Orphans)
		}
		if done || time.Since(lastSave) >= 5*time.Second {
			if e = checkpoint(); e != nil {
				c.Complete = false
				mu.Lock()
				publishIndexLocked(items, false)
				mu.Unlock()
				return fail(fmt.Errorf("Cloud progress could not be saved: %v", e))
			}
			lastSave = time.Now()
		}
		mu.Lock()
		publishIndexLocked(items, done)
		scanInfo["files"] = len(items)
		scanInfo["pages"] = pages
		scanInfo["version"] = indexVersion
		scanInfo["saved"] = true
		if done {
			scanInfo["phase"] = "complete"
			scanInfo["updated"] = c.Updated
			scanInfo["verified"] = c.Verified
		}
		mu.Unlock()
		if done {
			return items, nil
		}
		u = next
	}
	return fail(errors.New("Cloud index did not finish"))
}

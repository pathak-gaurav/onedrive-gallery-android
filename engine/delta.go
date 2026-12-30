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
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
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
	Drive          string                  `json:"drive"`
	Nodes          map[string]M            `json:"nodes"`
	Next           string                  `json:"next"`
	Delta          string                  `json:"delta"`
	Complete       bool                    `json:"complete"`
	Updated        string                  `json:"updated"`
	Verified       string                  `json:"verified"`
	Orphans        map[string]orphanRecord `json:"orphans,omitempty"`
	SharedVerified string                  `json:"sharedVerified,omitempty"`
	Verification   *verificationState      `json:"verification,omitempty"`
	IncludeShared  bool                    `json:"includeShared,omitempty"`
	LastError      string                  `json:"lastError,omitempty"`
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

const cacheKeySeparator = "\x1f"

func sharedCacheKey(drive, id string) string {
	return drive + cacheKeySeparator + id
}
func remoteReference(m M) (drive, id string, present bool) {
	remote := child(m, "remoteItem")
	if len(remote) == 0 {
		return "", "", false
	}
	return str(child(remote, "parentReference"), "driveId"), str(remote, "id"), true
}
func scanHalted(err error) bool {
	return canceled.Load() || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

type verifyFolderTask struct {
	Drive         string `json:"drive,omitempty"`
	ID            string `json:"id"`
	ParentKey     string `json:"parentKey"`
	SharedRootKey string `json:"sharedRootKey,omitempty"`
	CompleteKey   string `json:"completeKey,omitempty"`
}

type verificationState struct {
	RootID        string             `json:"rootId"`
	IncludeShared bool               `json:"includeShared"`
	Pending       []verifyFolderTask `json:"pending,omitempty"`
	Nodes         map[string]M       `json:"nodes"`
	Seen          map[string]bool    `json:"seen"`
	Files         int                `json:"files"`
	Folders       int                `json:"folders"`
	Started       string             `json:"started"`
}

type verificationCrawl struct {
	cache       *deltaCache
	state       *verificationState
	mu          sync.Mutex
	cond        *sync.Cond
	next        int
	active      int
	activeTasks map[string]verifyFolderTask
	fatal       error
	lastSave    time.Time
}

func verificationTaskKey(task verifyFolderTask) string {
	return task.Drive + cacheKeySeparator + task.ID
}
func freshVerificationState(ctx context.Context, includeShared bool) (*verificationState, error) {
	root, err := graph(ctx, "GET", rootURL("")+"?$select=id,name", nil, nil)
	if err != nil {
		return nil, err
	}
	rootID := str(root, "id")
	if rootID == "" {
		return nil, errors.New("OneDrive did not identify the root folder")
	}
	root["root"] = M{}
	task := verifyFolderTask{ID: rootID, ParentKey: rootID}
	return &verificationState{
		RootID:        rootID,
		IncludeShared: includeShared,
		Pending:       []verifyFolderTask{task},
		Nodes:         map[string]M{rootID: root},
		Seen:          map[string]bool{verificationTaskKey(task): true},
		Started:       time.Now().Format(time.RFC3339),
	}, nil
}
func reusableVerificationState(state *verificationState, includeShared bool) bool {
	if state == nil || state.IncludeShared != includeShared || state.RootID == "" || state.Nodes == nil || state.Seen == nil {
		return false
	}
	started, err := time.Parse(time.RFC3339, state.Started)
	return err == nil && time.Since(started) < 24*time.Hour
}
func (v *verificationCrawl) compactLocked() {
	if v.next == 0 {
		return
	}
	if v.next >= len(v.state.Pending) {
		v.state.Pending = nil
	} else {
		pending := append([]verifyFolderTask(nil), v.state.Pending[v.next:]...)
		v.state.Pending = pending
	}
	v.next = 0
}
func (v *verificationCrawl) progressLocked() {
	mu.Lock()
	scanInfo["verifyFiles"] = v.state.Files
	scanInfo["verifyFolders"] = v.state.Folders
	scanInfo["verifyPending"] = len(v.state.Pending) - v.next + v.active
	scanInfo["version"] = indexVersion
	mu.Unlock()
}
func (v *verificationCrawl) saveCheckpointLocked() error {
	v.compactLocked()
	pending := make([]verifyFolderTask, 0, len(v.activeTasks)+len(v.state.Pending))
	for _, task := range v.activeTasks {
		pending = append(pending, task)
	}
	pending = append(pending, v.state.Pending...)
	cacheCopy := *v.cache
	stateCopy := *v.state
	stateCopy.Pending = pending
	cacheCopy.Verification = &stateCopy
	return saveDelta(&cacheCopy)
}
func (v *verificationCrawl) checkpointLocked(force bool) {
	if !force && time.Since(v.lastSave) < 10*time.Second {
		return
	}
	if err := v.saveCheckpointLocked(); err != nil && v.fatal == nil {
		v.fatal = fmt.Errorf("Verification progress could not be saved: %v", err)
	}
	v.lastSave = time.Now()
}
func (v *verificationCrawl) markSharedErrorLocked(rootKey string, err error) {
	if rootKey == "" {
		return
	}
	if node, ok := v.state.Nodes[rootKey]; ok {
		node["sharedError"] = err.Error()
		delete(node, "sharedComplete")
	}
}
func (v *verificationCrawl) enqueueLocked(task verifyFolderTask) {
	key := verificationTaskKey(task)
	if v.state.Seen[key] {
		if task.SharedRootKey != "" {
			v.markSharedErrorLocked(task.SharedRootKey, errors.New("OneDrive returned a recursive shared folder reference"))
		} else if v.fatal == nil {
			v.fatal = errors.New("OneDrive returned a recursive folder reference")
		}
		return
	}
	v.state.Seen[key] = true
	v.state.Pending = append(v.state.Pending, task)
}
func (v *verificationCrawl) processEntriesLocked(task verifyFolderTask, entries []M) bool {
	v.state.Folders++
	if task.CompleteKey != "" {
		if node, ok := v.state.Nodes[task.CompleteKey]; ok {
			delete(node, "sharedError")
			node["sharedComplete"] = true
		}
	}
	for _, m := range entries {
		if _, deleted := m["deleted"]; deleted {
			continue
		}
		childID := str(m, "id")
		if childID == "" {
			v.fatal = errors.New("OneDrive returned an item without an ID")
			return false
		}
		key := childID
		if task.Drive != "" {
			key = sharedCacheKey(task.Drive, childID)
			m["cacheDrive"] = task.Drive
			m["cacheId"] = childID
		}
		parent := child(m, "parentReference")
		parent["id"] = task.ParentKey
		m["parentReference"] = parent
		if task.SharedRootKey != "" {
			m["sharedRootKey"] = task.SharedRootKey
		}
		remoteDrive, remoteID, isRemote := remoteReference(m)
		v.state.Nodes[key] = m
		special := str(child(m, "specialFolder"), "name")
		if strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault") {
			continue
		}
		if isRemote {
			if !v.state.IncludeShared {
				m["sharedRoot"] = false
				m["sharedSkipped"] = true
				continue
			}
			delete(m, "sharedSkipped")
			m["sharedRoot"] = true
			if remoteDrive == "" || remoteID == "" {
				m["sharedError"] = "Microsoft did not identify the shared location"
				continue
			}
			if _, folder := m["folder"]; !folder {
				if _, remoteFolder := child(m, "remoteItem")["folder"]; !remoteFolder {
					m["sharedError"] = "Shared files without a folder are not supported"
					continue
				}
			}
			rootKey := task.SharedRootKey
			if task.Drive == "" {
				rootKey = key
				m["sharedRootKey"] = rootKey
			}
			v.enqueueLocked(verifyFolderTask{Drive: remoteDrive, ID: remoteID, ParentKey: key, SharedRootKey: rootKey, CompleteKey: key})
			continue
		}
		if _, file := m["file"]; file {
			v.state.Files++
		}
		if _, folder := m["folder"]; folder {
			v.enqueueLocked(verifyFolderTask{Drive: task.Drive, ID: childID, ParentKey: key, SharedRootKey: task.SharedRootKey})
		}
	}
	return v.fatal == nil
}
func (v *verificationCrawl) worker(ctx context.Context) {
	for {
		v.mu.Lock()
		for v.fatal == nil && v.next >= len(v.state.Pending) && v.active > 0 {
			v.cond.Wait()
		}
		if v.fatal != nil || (v.next >= len(v.state.Pending) && v.active == 0) {
			v.mu.Unlock()
			return
		}
		task := v.state.Pending[v.next]
		v.next++
		v.active++
		v.activeTasks[verificationTaskKey(task)] = task
		v.progressLocked()
		v.mu.Unlock()

		entries, err := childrenInDrive(ctx, task.Drive, task.ID)

		v.mu.Lock()
		v.active--
		delete(v.activeTasks, verificationTaskKey(task))
		if err != nil {
			if task.SharedRootKey != "" && !scanHalted(err) {
				v.markSharedErrorLocked(task.SharedRootKey, err)
			} else {
				v.state.Pending = append(v.state.Pending, task)
				if v.fatal == nil {
					v.fatal = err
				}
			}
		} else if v.fatal == nil {
			if !v.processEntriesLocked(task, entries) {
				v.state.Pending = append(v.state.Pending, task)
			}
		} else {
			v.state.Pending = append(v.state.Pending, task)
		}
		v.progressLocked()
		v.checkpointLocked(false)
		v.cond.Broadcast()
		v.mu.Unlock()
	}
}
func (v *verificationCrawl) run(ctx context.Context) error {
	v.cond = sync.NewCond(&v.mu)
	v.lastSave = time.Now()
	workers := 4
	var wg sync.WaitGroup
	for i := 0; i < workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			v.worker(ctx)
		}()
	}
	wg.Wait()
	v.mu.Lock()
	defer v.mu.Unlock()
	if saveErr := v.saveCheckpointLocked(); saveErr != nil && v.fatal == nil {
		v.fatal = fmt.Errorf("Verification progress could not be saved: %v", saveErr)
	}
	if v.fatal != nil {
		return v.fatal
	}
	if len(v.state.Pending) != 0 {
		return errors.New("OneDrive verification did not finish its folder queue")
	}
	return nil
}
func verifyCloudNodes(ctx context.Context, c *deltaCache, includeShared bool) (map[string]M, error) {
	state := c.Verification
	if !reusableVerificationState(state, includeShared) {
		fresh, err := freshVerificationState(ctx, includeShared)
		if err != nil {
			return nil, err
		}
		state = fresh
		c.Verification = state
	}
	crawl := &verificationCrawl{cache: c, state: state, activeTasks: map[string]verifyFolderTask{}}
	if err := crawl.run(ctx); err != nil {
		return nil, err
	}
	c.Verification = nil
	return state.Nodes, nil
}
func scanCloudNodes(ctx context.Context, includeSharedOption ...bool) (map[string]M, error) {
	includeShared := len(includeSharedOption) > 0 && includeSharedOption[0]
	c := &deltaCache{Drive: config.GetValue("phone", "drive_id"), Nodes: map[string]M{}, Orphans: map[string]orphanRecord{}}
	return verifyCloudNodes(ctx, c, includeShared)
}

func walkSharedSubtree(ctx context.Context, drive, id, parentKey, rootKey string, out map[string]M, visiting map[string]bool) error {
	visitKey := drive + cacheKeySeparator + id
	if visiting[visitKey] {
		return errors.New("OneDrive returned a recursive shared folder reference")
	}
	visiting[visitKey] = true
	defer delete(visiting, visitKey)
	entries, err := childrenInDrive(ctx, drive, id)
	if err != nil {
		return err
	}
	for _, m := range entries {
		if canceled.Load() {
			return errors.New("Scan paused; continue comparison to resume saved progress")
		}
		if _, deleted := m["deleted"]; deleted {
			continue
		}
		childID := str(m, "id")
		if childID == "" {
			return errors.New("OneDrive returned a shared item without an ID")
		}
		key := sharedCacheKey(drive, childID)
		m["cacheDrive"] = drive
		m["cacheId"] = childID
		m["sharedRootKey"] = rootKey
		parent := child(m, "parentReference")
		parent["id"] = parentKey
		m["parentReference"] = parent
		remoteDrive, remoteID, isRemote := remoteReference(m)
		special := str(child(m, "specialFolder"), "name")
		if strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault") {
			out[key] = m
			continue
		}
		if isRemote {
			m["sharedRoot"] = true
			out[key] = m
			if remoteDrive == "" || remoteID == "" {
				m["sharedError"] = "Microsoft did not identify the shared location"
				continue
			}
			if _, folder := m["folder"]; !folder {
				if _, remoteFolder := child(m, "remoteItem")["folder"]; !remoteFolder {
					m["sharedError"] = "Shared files without a folder are not supported"
					continue
				}
			}
			if err := walkSharedSubtree(ctx, remoteDrive, remoteID, key, rootKey, out, visiting); err != nil {
				if scanHalted(err) {
					return err
				}
				m["sharedError"] = err.Error()
				continue
			}
			delete(m, "sharedError")
			m["sharedComplete"] = true
			continue
		}
		out[key] = m
		if _, folder := m["folder"]; folder {
			if err := walkSharedSubtree(ctx, drive, childID, key, rootKey, out, visiting); err != nil {
				return err
			}
		}
	}
	return nil
}

func refreshSharedFolders(ctx context.Context, c *deltaCache) error {
	roots := []string{}
	active := map[string]bool{}
	for key, node := range c.Nodes {
		if str(node, "cacheDrive") != "" {
			continue
		}
		if _, deleted := node["deleted"]; deleted {
			continue
		}
		_, _, present := remoteReference(node)
		if !present {
			continue
		}
		if _, folder := node["folder"]; !folder {
			if _, remoteFolder := child(node, "remoteItem")["folder"]; !remoteFolder {
				continue
			}
		}
		roots = append(roots, key)
		active[key] = true
	}
	slices.Sort(roots)
	if len(roots) == 0 {
		for key, node := range c.Nodes {
			if str(node, "cacheDrive") != "" {
				delete(c.Nodes, key)
			}
		}
		return nil
	}
	mu.Lock()
	scanInfo["phase"] = "shared"
	mu.Unlock()
	freshAll := map[string]M{}
	successful := map[string]bool{}
	failures := 0
	for _, rootKey := range roots {
		root := c.Nodes[rootKey]
		remoteDrive, remoteID, _ := remoteReference(root)
		root["sharedRoot"] = true
		delete(root, "sharedSkipped")
		if remoteDrive == "" || remoteID == "" {
			root["sharedError"] = "Microsoft did not identify the shared location"
			delete(root, "sharedComplete")
			failures++
			continue
		}
		fresh := map[string]M{}
		err := walkSharedSubtree(ctx, remoteDrive, remoteID, rootKey, rootKey, fresh, map[string]bool{})
		if err != nil {
			if scanHalted(err) {
				return err
			}
			root["sharedError"] = err.Error()
			delete(root, "sharedComplete")
			failures++
			continue
		}
		delete(root, "sharedError")
		root["sharedComplete"] = true
		successful[rootKey] = true
		for key, node := range fresh {
			freshAll[key] = node
		}
	}
	for key, node := range c.Nodes {
		if str(node, "cacheDrive") == "" {
			continue
		}
		owner := str(node, "sharedRootKey")
		if owner == "" {
			continue
		}
		if successful[owner] || !active[owner] {
			delete(c.Nodes, key)
		}
	}
	for key, node := range freshAll {
		c.Nodes[key] = node
	}
	mu.Lock()
	if failures > 0 {
		scanInfo["sharedError"] = fmt.Sprintf("%d shared folder(s) could not be read", failures)
	} else {
		delete(scanInfo, "sharedError")
	}
	mu.Unlock()
	return nil
}

type checksumRequest struct {
	Key   string
	Drive string
	ID    string
}

func missingChecksumIDs(nodes map[string]M) []checksumRequest {
	requests := []checksumRequest{}
	for key, m := range nodes {
		if _, file := m["file"]; !file || num(m, "size") <= 0 {
			continue
		}
		if _, deleted := m["deleted"]; deleted {
			continue
		}
		if vaultNode(m) {
			continue
		}
		if _, remote := m["remoteItem"]; remote {
			continue
		}
		hashes := child(child(m, "file"), "hashes")
		if str(hashes, "quickXorHash") == "" && str(hashes, "sha1Hash") == "" {
			id := str(m, "cacheId")
			if id == "" {
				id = str(m, "id")
			}
			requests = append(requests, checksumRequest{Key: key, Drive: str(m, "cacheDrive"), ID: id})
		}
	}
	slices.SortFunc(requests, func(a, b checksumRequest) int { return strings.Compare(a.Key, b.Key) })
	return requests
}
func batchGetItems(ctx context.Context, ids []checksumRequest) (map[string]M, error) {
	defaultDrive := url.PathEscape(config.GetValue("phone", "drive_id"))
	selected := url.QueryEscape("id,name,size,file,parentReference,eTag,lastModifiedDateTime,webUrl,image,video,photo")
	pending := append([]checksumRequest(nil), ids...)
	items := map[string]M{}
	for round := 0; round < 4 && len(pending) > 0; round++ {
		requests := make([]any, 0, len(pending))
		requestToItem := map[string]checksumRequest{}
		for i, item := range pending {
			requestID := strconv.Itoa(i + 1)
			requestToItem[requestID] = item
			drive := url.PathEscape(item.Drive)
			if item.Drive == "" {
				drive = defaultDrive
			}
			requests = append(requests, M{"id": requestID, "method": "GET", "url": "/drives/" + drive + "/items/" + url.PathEscape(item.ID) + "?$select=" + selected})
		}
		answer, err := graph(ctx, "POST", graphRoot+"/$batch", M{"requests": requests}, nil)
		if err != nil {
			return items, err
		}
		next := []checksumRequest{}
		queued := map[string]bool{}
		answered := map[string]bool{}
		delay := graphBackoff(round)
		for _, v := range list(answer, "responses") {
			response, ok := v.(map[string]any)
			if !ok {
				continue
			}
			item, found := requestToItem[str(response, "id")]
			if !found {
				continue
			}
			answered[item.Key] = true
			status := int(num(response, "status"))
			if status == 200 {
				body := child(response, "body")
				if str(body, "id") != "" {
					items[item.Key] = body
				}
				continue
			}
			if retryableGraphStatus(status) {
				if !queued[item.Key] {
					next = append(next, item)
					queued[item.Key] = true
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
		for _, item := range pending {
			if !answered[item.Key] && !queued[item.Key] {
				next = append(next, item)
				queued[item.Key] = true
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
func repairMissingHashes(ctx context.Context, c *deltaCache, includeSharedOption ...bool) error {
	includeShared := len(includeSharedOption) == 0 || includeSharedOption[0]
	ids := missingChecksumIDs(c.Nodes)
	if !includeShared {
		filtered := ids[:0]
		for _, item := range ids {
			if item.Drive == "" {
				filtered = append(filtered, item)
			}
		}
		ids = filtered
	}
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
		for key, item := range items {
			old := c.Nodes[key]
			merged := mergeDelta(old, item)
			if str(old, "cacheDrive") != "" {
				merged["parentReference"] = child(old, "parentReference")
				merged["cacheDrive"] = str(old, "cacheDrive")
				merged["cacheId"] = str(old, "cacheId")
			}
			c.Nodes[key] = merged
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
	indexByName = make(map[string][]Item)
	for _, i := range items {
		indexBySize[i.Size] = append(indexBySize[i.Size], i)
		indexByName[strings.ToLower(i.Name)] = append(indexByName[strings.ToLower(i.Name)], i)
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
		if unchanged {
			newHashes := child(copyFile, "hashes")
			mergedHashes := M{}
			for k, v := range newHashes {
				mergedHashes[k] = v
			}
			for _, algorithm := range []string{"quickXorHash", "sha1Hash"} {
				if str(mergedHashes, algorithm) == "" && str(oldHashes, algorithm) != "" {
					mergedHashes[algorithm] = oldHashes[algorithm]
				}
			}
			if len(mergedHashes) > 0 {
				copyFile["hashes"] = mergedHashes
			}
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
func deltaPaths(nodes map[string]M, includeShared bool) (map[string]string, map[string]bool) {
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
			if enabled, _ := m["sharedRoot"].(bool); !includeShared || !enabled {
				paths[id] = ""
				return "", false
			}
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
	for id := range nodes {
		resolve(id)
	}
	return paths, valid
}
func deltaItems(nodes map[string]M, orphans map[string]orphanRecord, includeSharedOption ...bool) []Item {
	includeShared := len(includeSharedOption) > 0 && includeSharedOption[0]
	paths, valid := deltaPaths(nodes, includeShared)
	items := make([]Item, 0, len(nodes))
	for id, m := range nodes {
		if _, file := m["file"]; !file {
			continue
		}
		if !includeShared && str(m, "cacheDrive") != "" {
			continue
		}
		if _, orphan := orphans[id]; orphan {
			item := toItem(m, str(m, "name"))
			item.Unresolved = true
			items = append(items, item)
			continue
		}
		if valid[id] {
			items = append(items, toItem(m, paths[id]))
		}
	}
	return items
}

var scanErrorURLPattern = regexp.MustCompile(`https?://\S+`)

func sanitizeScanError(text string) string {
	text = scanErrorURLPattern.ReplaceAllString(text, "[link removed]")
	parts := strings.Fields(text)
	for i, part := range parts {
		trimmed := strings.Trim(part, "(),.;")
		lower := strings.ToLower(trimmed)
		secret := strings.Contains(lower, "access_token") || strings.Contains(lower, "refresh_token") || strings.Contains(lower, "authorization:") || strings.HasPrefix(lower, "bearer ")
		if secret || len(trimmed) > 120 {
			parts[i] = "[redacted]"
		}
	}
	text = strings.Join(parts, " ")
	if len(text) > 500 {
		text = text[:500] + "…"
	}
	return text
}

type scanExcludedItem struct {
	Name   string `json:"name"`
	Path   string `json:"path,omitempty"`
	Reason string `json:"reason"`
}

type scanTopFolder struct {
	Name       string `json:"name"`
	Folders    int    `json:"folders"`
	Files      int    `json:"files"`
	Photos     int    `json:"photos"`
	Videos     int    `json:"videos"`
	NoChecksum int    `json:"noChecksum"`
}

type scanCoverageReport struct {
	Complete            bool               `json:"complete"`
	VerificationPending bool               `json:"verificationPending"`
	IncludeShared       bool               `json:"includeShared"`
	Updated             string             `json:"updated,omitempty"`
	Verified            string             `json:"verified,omitempty"`
	LastError           string             `json:"lastError,omitempty"`
	Folders             int                `json:"folders"`
	Files               int                `json:"files"`
	Photos              int                `json:"photos"`
	Videos              int                `json:"videos"`
	NoChecksum          int                `json:"noChecksum"`
	Excluded            []scanExcludedItem `json:"excluded"`
	ExcludedTotal       int                `json:"excludedTotal"`
	Orphans             []orphanRecord     `json:"orphans"`
	TopFolders          []scanTopFolder    `json:"topFolders"`
}

func topLevelName(p string, folder bool) string {
	if p == "" {
		return "(OneDrive root)"
	}
	if slash := strings.Index(p, "/"); slash >= 0 {
		return p[:slash]
	}
	if folder {
		return p
	}
	return "(OneDrive root)"
}
func vaultNode(m M) bool {
	special := str(child(m, "specialFolder"), "name")
	return strings.EqualFold(special, "vault") || strings.EqualFold(special, "personalVault")
}
func scanExclusion(m M, includeShared bool) (scanExcludedItem, bool) {
	name := str(m, "name")
	if vaultNode(m) {
		return scanExcludedItem{Name: name, Reason: "Personal Vault is excluded for safety"}, true
	}
	_, _, remote := remoteReference(m)
	if !remote {
		return scanExcludedItem{}, false
	}
	sharedError := str(m, "sharedError")
	if sharedError != "" {
		return scanExcludedItem{Name: name, Reason: "Shared item could not be read: " + sanitizeScanError(sharedError)}, true
	}
	if !includeShared {
		return scanExcludedItem{Name: name, Reason: "Shared folder skipped by the shared-folder setting"}, true
	}
	if _, folder := m["folder"]; !folder {
		if _, remoteFolder := child(m, "remoteItem")["folder"]; !remoteFolder {
			return scanExcludedItem{Name: name, Reason: "Shared files without a folder are not supported"}, true
		}
	}
	return scanExcludedItem{}, false
}
func buildScanReport(c *deltaCache) scanCoverageReport {
	includeShared := c.IncludeShared
	paths, valid := deltaPaths(c.Nodes, includeShared)
	items := deltaItems(c.Nodes, c.Orphans, includeShared)
	report := scanCoverageReport{
		Complete:            c.Complete && c.Next == "",
		VerificationPending: c.Verification != nil,
		IncludeShared:       includeShared,
		Updated:             c.Updated,
		Verified:            c.Verified,
		LastError:           sanitizeScanError(c.LastError),
		Excluded:            []scanExcludedItem{},
		Orphans:             []orphanRecord{},
		TopFolders:          []scanTopFolder{},
	}
	top := map[string]*scanTopFolder{}
	topFor := func(name string) *scanTopFolder {
		if entry := top[name]; entry != nil {
			return entry
		}
		entry := &scanTopFolder{Name: name}
		top[name] = entry
		return entry
	}
	for _, item := range items {
		report.Files++
		if item.Type == "image" {
			report.Photos++
		}
		if item.Type == "video" {
			report.Videos++
		}
		noChecksum := item.Hash == "" && item.SHA1 == ""
		if noChecksum {
			report.NoChecksum++
		}
		entry := topFor(topLevelName(item.Path, false))
		entry.Files++
		if item.Type == "image" {
			entry.Photos++
		}
		if item.Type == "video" {
			entry.Videos++
		}
		if noChecksum {
			entry.NoChecksum++
		}
	}
	excludedTotal := 0
	for id, m := range c.Nodes {
		if exclusion, skip := scanExclusion(m, includeShared); skip {
			if valid[id] {
				exclusion.Path = paths[id]
			}
			excludedTotal++
			if len(report.Excluded) < 200 {
				report.Excluded = append(report.Excluded, exclusion)
			}
			continue
		}
		if !includeShared && str(m, "cacheDrive") != "" {
			continue
		}
		if _, folder := m["folder"]; folder && valid[id] && paths[id] != "" {
			report.Folders++
			entry := topFor(topLevelName(paths[id], true))
			entry.Folders++
		}
	}
	report.ExcludedTotal = excludedTotal
	for _, orphan := range c.Orphans {
		if len(report.Orphans) < 200 {
			report.Orphans = append(report.Orphans, orphan)
		}
	}
	slices.SortFunc(report.Excluded, func(a, b scanExcludedItem) int {
		return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name))
	})
	slices.SortFunc(report.Orphans, func(a, b orphanRecord) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	for _, entry := range top {
		report.TopFolders = append(report.TopFolders, *entry)
	}
	slices.SortFunc(report.TopFolders, func(a, b scanTopFolder) int { return strings.Compare(strings.ToLower(a.Name), strings.ToLower(b.Name)) })
	return report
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
func unresolvedDeltaParent(nodes map[string]M, skip map[string]bool, includeShared bool) (string, string) {
	ids := make([]string, 0, len(nodes))
	for id, m := range nodes {
		if !includeShared && str(m, "cacheDrive") != "" {
			continue
		}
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
func repairDeltaParents(ctx context.Context, c *deltaCache, includeShared bool) error {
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
		fileID, parentID := unresolvedDeltaParent(c.Nodes, skip, includeShared)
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
func validateDelta(nodes map[string]M, orphans map[string]orphanRecord, includeShared bool) error {
	for id, m := range nodes {
		if _, file := m["file"]; !file {
			continue
		}
		if !includeShared && str(m, "cacheDrive") != "" {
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
func syncDelta(ctx context.Context, verify bool, includeSharedOption ...bool) ([]Item, error) {
	includeShared := len(includeSharedOption) > 0 && includeSharedOption[0]
	drive := config.GetValue("phone", "drive_id")
	c := loadDelta(drive)
	if c.Next == "" && !c.Complete {
		c.Nodes = map[string]M{}
		c.Orphans = map[string]orphanRecord{}
	}
	c.IncludeShared = includeShared
	resuming := c.Next != ""
	incremental := !resuming && c.Complete && c.Delta != ""
	mu.Lock()
	publishIndexLocked(deltaItems(c.Nodes, c.Orphans, includeShared), false)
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
		c.LastError = sanitizeScanError(err.Error())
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
				c = &deltaCache{Drive: drive, Nodes: map[string]M{}, Next: firstURL, IncludeShared: includeShared}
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
		items := deltaItems(c.Nodes, c.Orphans, includeShared)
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
			verifiedShared := false
			nonfatalErrors := []string{}
			verifyNeeded := c.Verification != nil || verificationDue(c) || (includeShared && c.SharedVerified == "")
			if verify && verifyNeeded {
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
				verifiedNodes, verifyErr := verifyCloudNodes(ctx, c, includeShared)
				if verifyErr != nil {
					if canceled.Load() {
						return fail(fmt.Errorf("OneDrive folder verification could not finish: %v", verifyErr))
					}
					// The delta feed is already a complete recursive enumeration, so a
					// failed verification pass must not hold back scan completion. The
					// unchanged Verified timestamp retries the crawl on a later scan.
					nonfatalErrors = append(nonfatalErrors, "Folder verification: "+verifyErr.Error())
					mu.Lock()
					scanInfo["verifyError"] = verifyErr.Error()
					mu.Unlock()
				} else {
					failedSharedRoots := map[string]bool{}
					for id, node := range verifiedNodes {
						if str(node, "cacheDrive") == "" && str(node, "sharedError") != "" {
							failedSharedRoots[id] = true
						}
					}
					reconciled := make(map[string]M, len(verifiedNodes))
					for id, node := range verifiedNodes {
						reconciled[id] = mergeDelta(c.Nodes[id], node)
					}
					for id, old := range c.Nodes {
						owner := str(old, "sharedRootKey")
						if owner != "" && failedSharedRoots[owner] {
							if _, present := reconciled[id]; !present {
								reconciled[id] = old
							}
						}
					}
					c.Nodes = reconciled
					c.Verified = time.Now().Format(time.RFC3339)
					if includeShared {
						c.SharedVerified = c.Verified
						verifiedShared = true
					}
					mu.Lock()
					delete(scanInfo, "verifyError")
					mu.Unlock()
					if e := checkpoint(); e != nil {
						return fail(fmt.Errorf("Verified cloud progress could not be saved: %v", e))
					}
				}
			}
			if verify && includeShared && !verifiedShared {
				if e := refreshSharedFolders(ctx, c); e != nil {
					return fail(fmt.Errorf("Shared folder refresh could not finish: %v", e))
				}
			}
			if verify {
				repairErr := repairMissingHashes(ctx, c, includeShared)
				if canceled.Load() {
					return fail(errors.New("Scan paused; continue comparison to resume saved progress"))
				}
				mu.Lock()
				if repairErr != nil {
					nonfatalErrors = append(nonfatalErrors, "Checksum repair: "+repairErr.Error())
					scanInfo["repairError"] = repairErr.Error()
				} else {
					delete(scanInfo, "repairError")
				}
				mu.Unlock()
			}
			if e := repairDeltaParents(ctx, c, includeShared); e != nil {
				return fail(e)
			}
			if e := validateDelta(c.Nodes, c.Orphans, includeShared); e != nil {
				return fail(e)
			}
			if len(nonfatalErrors) == 0 {
				c.LastError = ""
			} else {
				c.LastError = sanitizeScanError(strings.Join(nonfatalErrors, "; "))
			}
			items = deltaItems(c.Nodes, c.Orphans, includeShared)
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

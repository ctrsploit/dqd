package fsstream

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path"
	"sort"
	"strings"
	"time"
)

const (
	xattrPAXPrefix      = "SCHILY.xattr."
	whiteoutPrefix      = ".wh."
	whiteoutOpaque      = ".wh..wh..opq"
	overlayOpaqueXattr  = "trusted.overlay.opaque"
	inlinePayloadMaxLen = 4096
)

// LayerOpener opens a fresh uncompressed tar stream for a single OCI layer.
type LayerOpener func() (io.ReadCloser, error)

// MergeOptions controls how OCI layers are merged into a logical layer tree.
type MergeOptions struct {
	// CrossLayerWhiteouts converts unresolved .wh.<name> entries into Linux
	// overlayfs 0/0 character device whiteouts and .wh..wh..opq entries into
	// trusted.overlay.opaque=y directory xattrs. Enable for incremental delta
	// layers and synthetic whiteout verification fixtures.
	CrossLayerWhiteouts bool
}

// PayloadRef locates the byte contents of a regular file without unpacking it
// to a host directory.
type PayloadRef struct {
	Inline      []byte
	SourceLayer int
	EntryIndex  int
	SpoolOffset int64
	Size        int64
}

// LinkGroup represents a shared regular-file inode across one or more hardlinks.
type LinkGroup struct {
	Mode    int64
	Uid     int
	Gid     int
	Uname   string
	Gname   string
	ModTime time.Time
	Xattrs  map[string]string
	Payload *PayloadRef
}

// Node represents a single filesystem entry inside the merged in-memory VFS.
type Node struct {
	Path     string // clean relative path without leading slash; "" for root
	Typeflag byte
	Mode     int64
	Uid      int
	Gid      int
	Uname    string
	Gname    string
	ModTime  time.Time
	Devmajor int64
	Devminor int64
	Linkname string            // for symlinks (relative or absolute as stored)
	Xattrs   map[string]string // xattr name without "SCHILY.xattr." prefix
	LayerIdx int               // -1 for synthesized or injected entries
	Group    *LinkGroup        // non-nil for regular files and hardlinks
}

// Tree holds the merged logical layer index in memory.
type Tree struct {
	Nodes         map[string]*Node
	InjectedPaths []string
	StrippedPaths []string

	injectedSet map[string]struct{}
	strippedSet map[string]struct{}
}

// NewTree returns an initialized VFS tree containing only the root directory.
func NewTree() *Tree {
	t := &Tree{
		Nodes:       make(map[string]*Node),
		injectedSet: make(map[string]struct{}),
		strippedSet: make(map[string]struct{}),
	}
	t.Nodes[""] = &Node{
		Path:     "",
		Typeflag: tar.TypeDir,
		Mode:     0o755,
		LayerIdx: -1,
	}
	return t
}

// NormalizePath cleans a tar entry path into a canonical relative path
// without leading "/", "./", or trailing "/". Root directory maps to "".
func NormalizePath(raw string) (string, bool) {
	s := strings.TrimPrefix(raw, "./")
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimSuffix(s, "/")
	if s == "" || s == "." {
		return "", true
	}
	clean := path.Clean(s)
	if clean == "." || clean == "" {
		return "", true
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false
	}
	return clean, true
}

// MergeLayers performs Pass 1: sequentially reads tar headers from all layers
// into an in-memory VFS index without writing file payloads to disk.
func MergeLayers(layers []LayerOpener, opts MergeOptions) (*Tree, error) {
	tree := NewTree()
	opaqueInRange := make(map[string]bool)

	for layerIdx, openLayer := range layers {
		rc, err := openLayer()
		if err != nil {
			return nil, fmt.Errorf("open layer %d: %w", layerIdx, err)
		}
		err = applyLayerHeaders(tree, rc, layerIdx, opts, opaqueInRange)
		closeErr := rc.Close()
		if err != nil {
			return nil, fmt.Errorf("index layer %d: %w", layerIdx, err)
		}
		if closeErr != nil {
			return nil, fmt.Errorf("close layer %d: %w", layerIdx, closeErr)
		}
	}

	tree.ensureParents()
	return tree, nil
}

func applyLayerHeaders(tree *Tree, r io.Reader, layerIdx int, opts MergeOptions, opaqueInRange map[string]bool) error {
	tr := tar.NewReader(r)
	for entryIdx := 0; ; entryIdx++ {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read tar header %d: %w", entryIdx, err)
		}

		// Ignore global PAX headers and GNU longname metadata pseudo-entries.
		if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader ||
			hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
			continue
		}

		p, ok := NormalizePath(hdr.Name)
		if !ok {
			return fmt.Errorf("unsafe tar path %q in layer %d", hdr.Name, layerIdx)
		}
		if p != "" {
			p = tree.resolveParentSymlinks(p)
		}

		base := path.Base(p)
		dir := path.Dir(p)
		if dir == "." {
			dir = ""
		}

		// Handle OCI opaque directory marker (.wh..wh..opq).
		if p != "" && base == whiteoutOpaque {
			// OCI spec: opaque marker removes entries from LOWER layers only,
			// preserving sibling entries added in the same layer.
			tree.removeDescendantsBeforeLayer(dir, layerIdx)
			opaqueInRange[dir] = true
			if opts.CrossLayerWhiteouts {
				dirNode := tree.ensureDirNode(dir, layerIdx)
				if dirNode.Xattrs == nil {
					dirNode.Xattrs = make(map[string]string)
				}
				dirNode.Xattrs[overlayOpaqueXattr] = "y"
			}
			continue
		}

		// Handle OCI file/dir whiteout marker (.wh.<name>).
		if p != "" && strings.HasPrefix(base, whiteoutPrefix) {
			targetName := strings.TrimPrefix(base, whiteoutPrefix)
			targetPath := targetName
			if dir != "" {
				targetPath = dir + "/" + targetName
			}
			tree.removeSubtree(targetPath)
			if opts.CrossLayerWhiteouts && !hasOpaqueAncestor(targetPath, opaqueInRange) {
				tree.Nodes[targetPath] = &Node{
					Path:     targetPath,
					Typeflag: tar.TypeChar,
					Mode:     0,
					Uid:      0,
					Gid:      0,
					Devmajor: 0,
					Devminor: 0,
					LayerIdx: layerIdx,
				}
			}
			continue
		}

		xattrs := extractXattrs(hdr)

		switch hdr.Typeflag {
		case tar.TypeDir:
			existing, exists := tree.Nodes[p]
			if exists && existing.Typeflag != tar.TypeDir {
				tree.removeSubtree(p)
			}
			// Preserve trusted.overlay.opaque if marked opaque by an earlier or same
			// layer within this merge range.
			if exists && existing.Typeflag == tar.TypeDir {
				if val, ok := existing.Xattrs[overlayOpaqueXattr]; ok {
					if xattrs == nil {
						xattrs = make(map[string]string)
					}
					if _, already := xattrs[overlayOpaqueXattr]; !already {
						xattrs[overlayOpaqueXattr] = val
					}
				}
			}
			tree.Nodes[p] = &Node{
				Path:     p,
				Typeflag: tar.TypeDir,
				Mode:     hdr.Mode,
				Uid:      hdr.Uid,
				Gid:      hdr.Gid,
				Uname:    hdr.Uname,
				Gname:    hdr.Gname,
				ModTime:  hdr.ModTime,
				Xattrs:   xattrs,
				LayerIdx: layerIdx,
			}

		case tar.TypeReg, tar.TypeRegA:
			tree.removeSubtree(p)
			ref := &PayloadRef{
				SourceLayer: layerIdx,
				EntryIndex:  entryIdx,
				Size:        hdr.Size,
			}
			if hdr.Size == 0 {
				ref.Inline = []byte{}
			} else if hdr.Size <= inlinePayloadMaxLen {
				buf := make([]byte, hdr.Size)
				if _, err := io.ReadFull(tr, buf); err != nil {
					return fmt.Errorf("read inline payload %q: %w", p, err)
				}
				ref.Inline = buf
			}
			grp := &LinkGroup{
				Mode:    hdr.Mode,
				Uid:     hdr.Uid,
				Gid:     hdr.Gid,
				Uname:   hdr.Uname,
				Gname:   hdr.Gname,
				ModTime: hdr.ModTime,
				Xattrs:  xattrs,
				Payload: ref,
			}
			tree.Nodes[p] = &Node{
				Path:     p,
				Typeflag: tar.TypeReg,
				Mode:     hdr.Mode,
				Uid:      hdr.Uid,
				Gid:      hdr.Gid,
				Uname:    hdr.Uname,
				Gname:    hdr.Gname,
				ModTime:  hdr.ModTime,
				Xattrs:   xattrs,
				LayerIdx: layerIdx,
				Group:    grp,
			}

		case tar.TypeLink:
			linkTarget, ok := NormalizePath(hdr.Linkname)
			if !ok {
				return fmt.Errorf("unsafe hardlink target %q for %q in layer %d", hdr.Linkname, p, layerIdx)
			}
			linkTarget = tree.resolveParentSymlinks(linkTarget)
			targetNode, exists := tree.Nodes[linkTarget]
			if !exists {
				return fmt.Errorf("dangling hardlink %q -> %q in layer %d", p, linkTarget, layerIdx)
			}
			tree.removeSubtree(p)
			if targetNode.Group != nil {
				tree.Nodes[p] = &Node{
					Path:     p,
					Typeflag: tar.TypeReg,
					LayerIdx: layerIdx,
					Group:    targetNode.Group,
				}
			} else {
				// Hardlink to non-regular entry (rare, e.g. device node/fifo): copy inode metadata.
				clone := *targetNode
				clone.Path = p
				clone.LayerIdx = layerIdx
				clone.Xattrs = maps.Clone(targetNode.Xattrs)
				tree.Nodes[p] = &clone
			}

		case tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo:
			tree.removeSubtree(p)
			tree.Nodes[p] = &Node{
				Path:     p,
				Typeflag: hdr.Typeflag,
				Mode:     hdr.Mode,
				Uid:      hdr.Uid,
				Gid:      hdr.Gid,
				Uname:    hdr.Uname,
				Gname:    hdr.Gname,
				ModTime:  hdr.ModTime,
				Devmajor: hdr.Devmajor,
				Devminor: hdr.Devminor,
				Linkname: hdr.Linkname,
				Xattrs:   xattrs,
				LayerIdx: layerIdx,
			}

		default:
			return fmt.Errorf("unsupported tar type %q for %q in layer %d", hdr.Typeflag, p, layerIdx)
		}
	}
}

func extractXattrs(hdr *tar.Header) map[string]string {
	var out map[string]string
	for k, v := range hdr.PAXRecords {
		if strings.HasPrefix(k, xattrPAXPrefix) {
			if out == nil {
				out = make(map[string]string)
			}
			out[strings.TrimPrefix(k, xattrPAXPrefix)] = v
		}
	}
	// Fallback for legacy tar headers populated via deprecated Xattrs map.
	//nolint:staticcheck // deliberate compatibility with older tar producers
	for k, v := range hdr.Xattrs {
		if out == nil {
			out = make(map[string]string)
		}
		if _, exists := out[k]; !exists {
			out[k] = v
		}
	}
	return out
}

func hasOpaqueAncestor(p string, opaqueInRange map[string]bool) bool {
	cur := path.Dir(p)
	for {
		if cur == "." {
			cur = ""
		}
		if opaqueInRange[cur] {
			return true
		}
		if cur == "" {
			return false
		}
		cur = path.Dir(cur)
	}
}

func (t *Tree) ensureDirNode(dir string, layerIdx int) *Node {
	if n, ok := t.Nodes[dir]; ok && n.Typeflag == tar.TypeDir {
		return n
	}
	n := &Node{
		Path:     dir,
		Typeflag: tar.TypeDir,
		Mode:     0o755,
		LayerIdx: layerIdx,
	}
	t.Nodes[dir] = n
	return n
}

// resolveParentSymlinks follows symlink ancestors (e.g. merged-usr lib -> usr/lib,
// sbin -> usr/sbin) without dereferencing the leaf component itself.
func (t *Tree) resolveParentSymlinks(relPath string) string {
	const maxHops = 16
	cur := relPath
	for hop := 0; hop < maxHops; hop++ {
		parts := strings.Split(cur, "/")
		if len(parts) <= 1 {
			return cur
		}
		rewritten := false
		for i := 0; i < len(parts)-1; i++ {
			anc := strings.Join(parts[:i+1], "/")
			n, ok := t.Nodes[anc]
			if !ok || n.Typeflag != tar.TypeSymlink {
				continue
			}
			var target string
			if strings.HasPrefix(n.Linkname, "/") {
				target = strings.TrimPrefix(n.Linkname, "/")
			} else if i == 0 {
				target = n.Linkname
			} else {
				target = strings.Join(parts[:i], "/") + "/" + n.Linkname
			}
			rest := strings.Join(parts[i+1:], "/")
			joined, valid := NormalizePath(target + "/" + rest)
			if !valid || joined == "" {
				return cur
			}
			cur = joined
			rewritten = true
			break
		}
		if !rewritten {
			return cur
		}
	}
	return cur
}

// ResolveSymlink follows a path (including its leaf if it is a symlink) within
// the VFS tree and returns the target canonical relative path.
func (t *Tree) ResolveSymlink(relPath string) string {
	const maxHops = 16
	cur, ok := NormalizePath(relPath)
	if !ok || cur == "" {
		return cur
	}
	for hop := 0; hop < maxHops; hop++ {
		cur = t.resolveParentSymlinks(cur)
		n, exists := t.Nodes[cur]
		if !exists || n.Typeflag != tar.TypeSymlink {
			return cur
		}
		var next string
		if strings.HasPrefix(n.Linkname, "/") {
			next = strings.TrimPrefix(n.Linkname, "/")
		} else {
			dir := path.Dir(cur)
			if dir == "." {
				next = n.Linkname
			} else {
				next = dir + "/" + n.Linkname
			}
		}
		resolved, valid := NormalizePath(next)
		if !valid || resolved == "" {
			return cur
		}
		cur = resolved
	}
	return cur
}

func (t *Tree) ensureParents() {
	keys := make([]string, 0, len(t.Nodes))
	for p := range t.Nodes {
		if p != "" {
			keys = append(keys, p)
		}
	}
	for _, p := range keys {
		cur := path.Dir(p)
		for cur != "." && cur != "" {
			if _, exists := t.Nodes[cur]; !exists {
				t.Nodes[cur] = &Node{
					Path:     cur,
					Typeflag: tar.TypeDir,
					Mode:     0o755,
					LayerIdx: -1,
				}
			}
			cur = path.Dir(cur)
		}
	}
	if _, ok := t.Nodes[""]; !ok {
		t.Nodes[""] = &Node{
			Path:     "",
			Typeflag: tar.TypeDir,
			Mode:     0o755,
			LayerIdx: -1,
		}
	}
}

func (t *Tree) removeDescendantsBeforeLayer(dir string, layerIdx int) {
	prefix := ""
	if dir != "" {
		prefix = dir + "/"
	}
	for p, n := range t.Nodes {
		if p == "" || p == dir {
			continue
		}
		if prefix == "" || strings.HasPrefix(p, prefix) {
			if n.LayerIdx < layerIdx {
				delete(t.Nodes, p)
			}
		}
	}
}

func (t *Tree) removeSubtree(p string) {
	if p == "" {
		return
	}
	delete(t.Nodes, p)
	prefix := p + "/"
	for k := range t.Nodes {
		if strings.HasPrefix(k, prefix) {
			delete(t.Nodes, k)
		}
	}
}

// StripPath removes absOrRelPath and all descendants from the tree and records
// the canonical absolute path in StrippedPaths if any entry was removed.
func (t *Tree) StripPath(absOrRelPath string) bool {
	p, ok := NormalizePath(absOrRelPath)
	if !ok || p == "" {
		return false
	}
	p = t.resolveParentSymlinks(p)
	removed := false
	if _, exists := t.Nodes[p]; exists {
		delete(t.Nodes, p)
		removed = true
	}
	prefix := p + "/"
	for k := range t.Nodes {
		if strings.HasPrefix(k, prefix) {
			delete(t.Nodes, k)
			removed = true
		}
	}
	if removed {
		t.recordStripped("/" + p)
	}
	return removed
}

// PutFile injects or replaces a regular file with inline bytes and records its
// canonical absolute path in InjectedPaths.
func (t *Tree) PutFile(absPath string, data []byte, mode int64) error {
	return t.putFile(absPath, data, mode, true)
}

// PutFileUntracked writes a regular file into the VFS without recording it in
// Provenance.InjectedPaths (used for transient kernel staging such as depmod).
func (t *Tree) PutFileUntracked(absPath string, data []byte, mode int64) error {
	return t.putFile(absPath, data, mode, false)
}

func (t *Tree) putFile(absPath string, data []byte, mode int64, track bool) error {
	p, ok := NormalizePath(absPath)
	if !ok || p == "" {
		return fmt.Errorf("invalid inject path %q", absPath)
	}
	p = t.resolveParentSymlinks(p)
	t.removeSubtree(p)
	cp := append([]byte(nil), data...)
	grp := &LinkGroup{
		Mode: mode,
		Payload: &PayloadRef{
			Inline:      cp,
			SourceLayer: -1,
			EntryIndex:  -1,
			Size:        int64(len(cp)),
		},
	}
	t.Nodes[p] = &Node{
		Path:     p,
		Typeflag: tar.TypeReg,
		Mode:     mode,
		LayerIdx: -1,
		Group:    grp,
	}
	t.ensureParents()
	if track {
		t.recordInjected("/" + p)
	}
	return nil
}

// PutDir ensures a directory exists with the specified permissions.
func (t *Tree) PutDir(absPath string, mode int64) error {
	p, ok := NormalizePath(absPath)
	if !ok || p == "" {
		return fmt.Errorf("invalid dir path %q", absPath)
	}
	p = t.resolveParentSymlinks(p)
	if existing, exists := t.Nodes[p]; exists && existing.Typeflag == tar.TypeDir {
		existing.Mode = mode
		return nil
	}
	t.removeSubtree(p)
	t.Nodes[p] = &Node{
		Path:     p,
		Typeflag: tar.TypeDir,
		Mode:     mode,
		LayerIdx: -1,
	}
	t.ensureParents()
	return nil
}

// PutSymlink injects or replaces a symlink and records its canonical absolute
// path in InjectedPaths.
func (t *Tree) PutSymlink(absPath, target string) error {
	p, ok := NormalizePath(absPath)
	if !ok || p == "" {
		return fmt.Errorf("invalid symlink path %q", absPath)
	}
	p = t.resolveParentSymlinks(p)
	t.removeSubtree(p)
	t.Nodes[p] = &Node{
		Path:     p,
		Typeflag: tar.TypeSymlink,
		Mode:     0o777,
		Linkname: target,
		LayerIdx: -1,
	}
	t.ensureParents()
	t.recordInjected("/" + p)
	return nil
}

func (t *Tree) recordInjected(absPath string) {
	if _, ok := t.injectedSet[absPath]; ok {
		return
	}
	t.injectedSet[absPath] = struct{}{}
	t.InjectedPaths = append(t.InjectedPaths, absPath)
	sort.Strings(t.InjectedPaths)
}

func (t *Tree) recordStripped(absPath string) {
	if _, ok := t.strippedSet[absPath]; ok {
		return
	}
	t.strippedSet[absPath] = struct{}{}
	t.StrippedPaths = append(t.StrippedPaths, absPath)
	sort.Strings(t.StrippedPaths)
}

// ReadFiles loads the raw contents of all regular files in the tree matching
// predicate, streaming directly from layers without extracting to host dirs.
func (t *Tree) ReadFiles(layers []LayerOpener, predicate func(relPath string, n *Node) bool) (map[string][]byte, error) {
	result := make(map[string][]byte)
	wantedByLayer := make(map[int]map[int][]string)

	for p, n := range t.Nodes {
		if n.Group == nil || n.Group.Payload == nil {
			continue
		}
		if !predicate(p, n) {
			continue
		}
		ref := n.Group.Payload
		if ref.Inline != nil {
			result[p] = append([]byte(nil), ref.Inline...)
			continue
		}
		if wantedByLayer[ref.SourceLayer] == nil {
			wantedByLayer[ref.SourceLayer] = make(map[int][]string)
		}
		wantedByLayer[ref.SourceLayer][ref.EntryIndex] = append(wantedByLayer[ref.SourceLayer][ref.EntryIndex], p)
	}

	if len(wantedByLayer) == 0 {
		return result, nil
	}

	layerIDs := make([]int, 0, len(wantedByLayer))
	for lid := range wantedByLayer {
		layerIDs = append(layerIDs, lid)
	}
	sort.Ints(layerIDs)

	for _, lid := range layerIDs {
		entries := wantedByLayer[lid]
		rc, err := layers[lid]()
		if err != nil {
			return nil, fmt.Errorf("open layer %d for extract: %w", lid, err)
		}
		tr := tar.NewReader(rc)
		for idx := 0; ; idx++ {
			hdr, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				_ = rc.Close()
				return nil, fmt.Errorf("read layer %d entry %d: %w", lid, idx, err)
			}
			if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader ||
				hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
				continue
			}
			paths, ok := entries[idx]
			if !ok {
				continue
			}
			data, err := io.ReadAll(tr)
			if err != nil {
				_ = rc.Close()
				return nil, fmt.Errorf("read payload layer %d entry %d: %w", lid, idx, err)
			}
			for _, p := range paths {
				result[p] = data
			}
		}
		if err := rc.Close(); err != nil {
			return nil, fmt.Errorf("close layer %d after extract: %w", lid, err)
		}
	}

	return result, nil
}

// RestoreFileFrom replaces dstAbs with the existing node at srcAbs (moving
// its inode payload/metadata without loading payload bytes into RAM) and removes
// srcAbs. Used to undo container dpkg-divert stubs such as /sbin/initctl.distrib.
func (t *Tree) RestoreFileFrom(dstAbs, srcAbs string) bool {
	dst, ok1 := NormalizePath(dstAbs)
	src, ok2 := NormalizePath(srcAbs)
	if !ok1 || !ok2 || dst == "" || src == "" || dst == src {
		return false
	}
	dst = t.resolveParentSymlinks(dst)
	src = t.resolveParentSymlinks(src)
	srcNode, exists := t.Nodes[src]
	if !exists {
		return false
	}
	t.removeSubtree(dst)
	cloned := *srcNode
	cloned.Path = dst
	t.Nodes[dst] = &cloned
	delete(t.Nodes, src)
	t.ensureParents()
	t.recordInjected("/" + dst)
	t.recordStripped("/" + src)
	return true
}

// EstimateStats computes the total unique surviving regular-file payload bytes
// and total node count in the VFS tree (used to size single_ext4 images cleanly).
func (t *Tree) EstimateStats() (fileBytes int64, nodeCount int64) {
	return t.EstimateSubtreeStats("")
}

// EstimateSubtreeStats computes the total unique surviving regular-file payload
// bytes and node count under prefix (or the entire tree when prefix == "").
func (t *Tree) EstimateSubtreeStats(prefix string) (fileBytes int64, nodeCount int64) {
	normPrefix := ""
	if prefix != "" {
		var ok bool
		normPrefix, ok = NormalizePath(prefix)
		if !ok {
			return 0, 0
		}
	}
	seen := make(map[*PayloadRef]struct{})
	for p, n := range t.Nodes {
		if normPrefix != "" && p != normPrefix && !strings.HasPrefix(p, normPrefix+"/") {
			continue
		}
		nodeCount++
		if n.Group != nil && n.Group.Payload != nil {
			if _, ok := seen[n.Group.Payload]; !ok {
				seen[n.Group.Payload] = struct{}{}
				fileBytes += n.Group.Payload.Size
			}
		}
	}
	return fileBytes, nodeCount
}

// WriteTarOptions controls canonical tar stream emission.
type WriteTarOptions struct {
	// EmitRootEntry emits an explicit "./" root directory header (including any
	// root-level xattrs such as security.selinux). Supported by mkfs.erofs and
	// dqd-tar2ext4; must be false for sqfstar which rejects "." pathnames.
	EmitRootEntry bool
}

// WriteTar streams the entire merged VFS as a deterministic, lexicographically
// ordered PAX tar stream to w.
//
// Only surviving non-inline regular file payloads are spooled into a single
// temporary file under tempDir (deleted immediately on return), keeping peak
// temporary disk usage strictly <= 1.0x surviving regular file bytes with zero
// host directory extraction, mknod, chown, or setxattr syscalls.
func (t *Tree) WriteTar(layers []LayerOpener, tempDir string, w io.Writer) error {
	return t.WriteSubtreeTarWithOptions(layers, tempDir, "", WriteTarOptions{}, w)
}

// WriteTarWithOptions streams the entire merged VFS with explicit tar options.
func (t *Tree) WriteTarWithOptions(layers []LayerOpener, tempDir string, opts WriteTarOptions, w io.Writer) error {
	return t.WriteSubtreeTarWithOptions(layers, tempDir, "", opts, w)
}

// WriteSubtreeTar streams either the full tree (prefix == "") or a stripped
// subtree rooted at prefix (e.g. "usr/lib/modules/6.8.0-79-generic") as a
// deterministic PAX tar stream to w.
func (t *Tree) WriteSubtreeTar(layers []LayerOpener, tempDir, prefix string, w io.Writer) error {
	return t.WriteSubtreeTarWithOptions(layers, tempDir, prefix, WriteTarOptions{}, w)
}

// WriteSubtreeTarWithOptions streams a subtree with configurable root entry emission.
func (t *Tree) WriteSubtreeTarWithOptions(layers []LayerOpener, tempDir, prefix string, opts WriteTarOptions, w io.Writer) error {
	t.ensureParents()

	normPrefix := ""
	if prefix != "" {
		var ok bool
		normPrefix, ok = NormalizePath(prefix)
		if !ok {
			return fmt.Errorf("invalid subtree prefix %q", prefix)
		}
	}

	// Collect selected nodes and map them to output paths.
	type emitItem struct {
		outPath string
		node    *Node
	}
	var items []emitItem
	for p, n := range t.Nodes {
		if normPrefix == "" {
			items = append(items, emitItem{outPath: p, node: n})
			continue
		}
		if p == normPrefix {
			items = append(items, emitItem{outPath: "", node: n})
		} else if strings.HasPrefix(p, normPrefix+"/") {
			items = append(items, emitItem{outPath: strings.TrimPrefix(p, normPrefix+"/"), node: n})
		}
	}
	sort.Slice(items, func(i, j int) bool {
		return items[i].outPath < items[j].outPath
	})

	// Identify unique non-inline surviving payloads to spool in Pass 2.
	wantedByLayer := make(map[int]map[int]*PayloadRef)
	seenRef := make(map[*PayloadRef]struct{})
	for _, it := range items {
		if it.node.Group == nil || it.node.Group.Payload == nil {
			continue
		}
		ref := it.node.Group.Payload
		if ref.Inline != nil || ref.Size == 0 {
			continue
		}
		if _, ok := seenRef[ref]; ok {
			continue
		}
		seenRef[ref] = struct{}{}
		if wantedByLayer[ref.SourceLayer] == nil {
			wantedByLayer[ref.SourceLayer] = make(map[int]*PayloadRef)
		}
		wantedByLayer[ref.SourceLayer][ref.EntryIndex] = ref
	}

	// Pass 2: sequentially spool only surviving payloads into one temp file.
	var spoolFile *os.File
	if len(wantedByLayer) > 0 {
		var err error
		spoolFile, err = os.CreateTemp(tempDir, "dqd-fsstream-spool-*.bin")
		if err != nil {
			return fmt.Errorf("create payload spool: %w", err)
		}
		spoolPath := spoolFile.Name()
		defer func() {
			_ = spoolFile.Close()
			_ = os.Remove(spoolPath)
		}()

		layerIDs := make([]int, 0, len(wantedByLayer))
		for lid := range wantedByLayer {
			layerIDs = append(layerIDs, lid)
		}
		sort.Ints(layerIDs)

		var offset int64
		for _, lid := range layerIDs {
			entries := wantedByLayer[lid]
			rc, err := layers[lid]()
			if err != nil {
				return fmt.Errorf("open layer %d for spool: %w", lid, err)
			}
			tr := tar.NewReader(rc)
			for idx := 0; ; idx++ {
				hdr, err := tr.Next()
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					_ = rc.Close()
					return fmt.Errorf("read layer %d entry %d: %w", lid, idx, err)
				}
				if hdr.Typeflag == tar.TypeXHeader || hdr.Typeflag == tar.TypeXGlobalHeader ||
					hdr.Typeflag == tar.TypeGNULongName || hdr.Typeflag == tar.TypeGNULongLink {
					continue
				}
				ref, ok := entries[idx]
				if !ok {
					continue
				}
				ref.SpoolOffset = offset
				n, err := io.Copy(spoolFile, tr)
				if err != nil {
					_ = rc.Close()
					return fmt.Errorf("spool payload layer %d entry %d: %w", lid, idx, err)
				}
				if n != ref.Size {
					_ = rc.Close()
					return fmt.Errorf("spool size mismatch layer %d entry %d: copied %d want %d", lid, idx, n, ref.Size)
				}
				offset += n
			}
			if err := rc.Close(); err != nil {
				return fmt.Errorf("close layer %d after spool: %w", lid, err)
			}
		}
	}

	// Pass 3: emit deterministic canonical PAX tar stream.
	tw := tar.NewWriter(w)
	emittedGroup := make(map[*LinkGroup]string)

	for _, it := range items {
		// Omit explicit "." root entry unless requested (sqfstar rejects "." pathnames,
		// while mkfs.erofs --tar=f and dqd-tar2ext4 accept "./" to carry root xattrs).
		if it.outPath == "" {
			if !opts.EmitRootEntry {
				continue
			}
			n := it.node
			hdr := &tar.Header{
				Format:     tar.FormatPAX,
				Name:       "./",
				Typeflag:   tar.TypeDir,
				Mode:       n.Mode,
				Uid:        n.Uid,
				Gid:        n.Gid,
				Uname:      n.Uname,
				Gname:      n.Gname,
				ModTime:    n.ModTime,
				PAXRecords: buildXattrPAX(n.Xattrs),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("write root header: %w", err)
			}
			continue
		}
		tarName := it.outPath
		n := it.node

		if n.Group != nil {
			grp := n.Group
			if firstPath, seen := emittedGroup[grp]; seen {
				hdr := &tar.Header{
					Format:   tar.FormatPAX,
					Name:     tarName,
					Typeflag: tar.TypeLink,
					Linkname: firstPath,
					Mode:     grp.Mode,
					Uid:      grp.Uid,
					Gid:      grp.Gid,
					Uname:    grp.Uname,
					Gname:    grp.Gname,
					ModTime:  grp.ModTime,
				}
				if err := tw.WriteHeader(hdr); err != nil {
					return fmt.Errorf("write hardlink header %q: %w", tarName, err)
				}
				continue
			}
			emittedGroup[grp] = tarName

			hdr := &tar.Header{
				Format:     tar.FormatPAX,
				Name:       tarName,
				Typeflag:   tar.TypeReg,
				Mode:       grp.Mode,
				Uid:        grp.Uid,
				Gid:        grp.Gid,
				Uname:      grp.Uname,
				Gname:      grp.Gname,
				Size:       grp.Payload.Size,
				ModTime:    grp.ModTime,
				PAXRecords: buildXattrPAX(grp.Xattrs),
			}
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("write reg header %q: %w", tarName, err)
			}
			if grp.Payload.Size > 0 {
				var src io.Reader
				if grp.Payload.Inline != nil {
					src = bytes.NewReader(grp.Payload.Inline)
				} else {
					src = io.NewSectionReader(spoolFile, grp.Payload.SpoolOffset, grp.Payload.Size)
				}
				if _, err := io.Copy(tw, src); err != nil {
					return fmt.Errorf("write payload %q: %w", tarName, err)
				}
			}
			continue
		}

		hdr := &tar.Header{
			Format:     tar.FormatPAX,
			Name:       tarName,
			Typeflag:   n.Typeflag,
			Mode:       n.Mode,
			Uid:        n.Uid,
			Gid:        n.Gid,
			Uname:      n.Uname,
			Gname:      n.Gname,
			ModTime:    n.ModTime,
			Devmajor:   n.Devmajor,
			Devminor:   n.Devminor,
			Linkname:   n.Linkname,
			PAXRecords: buildXattrPAX(n.Xattrs),
		}
		if n.Typeflag == tar.TypeDir && tarName != "." {
			hdr.Name = tarName + "/"
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("write header %q: %w", tarName, err)
		}
	}

	if err := tw.Close(); err != nil {
		return fmt.Errorf("close output tar: %w", err)
	}
	return nil
}

func buildXattrPAX(xattrs map[string]string) map[string]string {
	if len(xattrs) == 0 {
		return nil
	}
	pax := make(map[string]string, len(xattrs))
	for k, v := range xattrs {
		pax[xattrPAXPrefix+k] = v
	}
	return pax
}

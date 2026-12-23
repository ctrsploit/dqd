package fsstream

import (
	"archive/tar"
	"bufio"
	"bytes"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

const (
	selinuxXattrName = "security.selinux"
	fcTypeSocket     = byte('s') // distinct from all tar.Type* constants and 0 (any)
)

// SELinuxPrelabelResult summarizes offline build-time SELinux labeling.
type SELinuxPrelabelResult struct {
	HasAutorelabel bool
	SELinuxMode    string // "enforcing", "permissive", "disabled", or ""
	PolicyType     string // e.g. "targeted"
	Prelabelled    bool   // true when all nodes were pre-labeled and /.autorelabel stripped
	LabeledCount   int
}

type fcSub struct {
	src string
	dst string
}

type fcRule struct {
	expr       string
	re         *regexp.Regexp
	exact      bool
	fileType   byte // 0=any, tar.TypeReg, tar.TypeDir, tar.TypeSymlink, tar.TypeChar, tar.TypeBlock, tar.TypeFifo
	context    string
	stem       string // first path segment if fixed literal, else ""
	sourceRank int    // 0=file_contexts, 1=homedirs, 2=local
	prefixLen  int    // literal prefix length before first regex metachar
	order      int
}

type selinuxLabeler struct {
	subs     []fcSub
	exactMap map[string][]fcRule // exact literal path -> rules
	byStem   map[string][]fcRule // first path segment -> regex rules
	global   []fcRule            // regex rules without fixed first segment
}

// SELinuxPrelabeler holds a compiled guest file_contexts policy ready to apply
// security.selinux xattrs to VFS nodes across multiple build stages (before
// kernel module extraction and again after static guest config injection).
type SELinuxPrelabeler struct {
	Result  SELinuxPrelabelResult
	labeler *selinuxLabeler
}

// PrepareSELinuxPrelabel inspects tree for /.autorelabel and compiles the guest's
// /etc/selinux/<type>/contexts/files/file_contexts* tables in pure Go.
func PrepareSELinuxPrelabel(tree *Tree, layers []LayerOpener) (*SELinuxPrelabeler, error) {
	_, hasAuto := tree.Nodes[".autorelabel"]
	p := &SELinuxPrelabeler{
		Result: SELinuxPrelabelResult{HasAutorelabel: hasAuto},
	}
	if !hasAuto {
		return p, nil
	}

	cfgPath := tree.ResolveSymlink("etc/selinux/config")
	cfgFiles, err := tree.ReadFiles(layers, func(rel string, _ *Node) bool {
		return rel == cfgPath
	})
	if err != nil {
		return nil, fmt.Errorf("read /etc/selinux/config: %w", err)
	}
	mode, policyType := parseSELinuxConfig(cfgFiles[cfgPath])
	p.Result.SELinuxMode = mode
	if policyType == "" {
		policyType = "targeted"
	}
	p.Result.PolicyType = policyType

	if mode == "disabled" {
		tree.StripPath("/.autorelabel")
		p.Result.Prelabelled = true
		return p, nil
	}

	fcDir := "etc/selinux/" + policyType + "/contexts/files"
	wantPaths := map[string]bool{
		fcDir + "/file_contexts.subs_dist": true,
		fcDir + "/file_contexts.subs":      true,
		fcDir + "/file_contexts":           true,
		fcDir + "/file_contexts.homedirs":  true,
		fcDir + "/file_contexts.local":     true,
	}
	fcFiles, err := tree.ReadFiles(layers, func(rel string, _ *Node) bool {
		return wantPaths[rel]
	})
	if err != nil {
		return nil, fmt.Errorf("read SELinux file_contexts: %w", err)
	}
	if len(fcFiles[fcDir+"/file_contexts"]) == 0 {
		return p, nil
	}

	p.labeler = compileSELinuxLabeler(
		fcFiles[fcDir+"/file_contexts.subs_dist"],
		fcFiles[fcDir+"/file_contexts.subs"],
		fcFiles[fcDir+"/file_contexts"],
		fcFiles[fcDir+"/file_contexts.homedirs"],
		fcFiles[fcDir+"/file_contexts.local"],
	)
	p.Result.Prelabelled = true
	return p, nil
}

// Apply labels all currently unlabeled nodes in tree (preserving any explicit
// security.selinux xattrs already present) and removes /.autorelabel.
func (p *SELinuxPrelabeler) Apply(tree *Tree) int {
	if p == nil || p.labeler == nil {
		return 0
	}
	n := p.labeler.applyToTree(tree)
	p.Result.LabeledCount += n
	tree.StripPath("/.autorelabel")
	return n
}

// ApplySELinuxPrelabel detects /.autorelabel in tree, parses the guest's
// /etc/selinux/<type>/contexts/files/file_contexts* tables in pure Go, applies
// security.selinux xattrs to all unlabeled nodes (preserving any explicit xattr
// already set on a node), and strips /.autorelabel so layered_overlay VMs boot
// cleanly in Enforcing mode without triggering full-disk copy-up.
func ApplySELinuxPrelabel(tree *Tree, layers []LayerOpener) (*SELinuxPrelabelResult, error) {
	p, err := PrepareSELinuxPrelabel(tree, layers)
	if err != nil {
		return nil, err
	}
	p.Apply(tree)
	res := p.Result
	return &res, nil
}

func parseSELinuxConfig(data []byte) (mode, policyType string) {
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.TrimSpace(k)
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "SELINUX":
			mode = strings.ToLower(v)
		case "SELINUXTYPE":
			policyType = v
		}
	}
	return mode, policyType
}

func compileSELinuxLabeler(subsDist, subsLocal, mainFC, homedirsFC, localFC []byte) *selinuxLabeler {
	l := &selinuxLabeler{
		exactMap: make(map[string][]fcRule),
		byStem:   make(map[string][]fcRule),
	}

	parseSubs := func(data []byte) {
		sc := bufio.NewScanner(bytes.NewReader(data))
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) >= 2 {
				src := strings.TrimRight(fields[0], "/")
				dst := strings.TrimRight(fields[1], "/")
				if src != "" && dst != "" {
					l.subs = append(l.subs, fcSub{src: src, dst: dst})
				}
			}
		}
	}
	parseSubs(subsDist)
	parseSubs(subsLocal)
	// Sort substitutions longest-prefix-first so more specific prefixes match first.
	sort.SliceStable(l.subs, func(i, j int) bool {
		return len(l.subs[i].src) > len(l.subs[j].src)
	})

	order := 0
	parseFC := func(data []byte, rank int) {
		if len(data) == 0 {
			return
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 64*1024), 1024*1024)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			fields := strings.Fields(line)
			if len(fields) < 2 {
				continue
			}
			expr := fields[0]
			var ftype byte
			var ctx string
			if len(fields) >= 3 && isFileTypeFlag(fields[1]) {
				ftype = parseFileTypeFlag(fields[1])
				ctx = fields[2]
			} else {
				ctx = fields[1]
			}
			if ctx == "" {
				continue
			}

			order++
			rule := fcRule{
				expr:       expr,
				fileType:   ftype,
				context:    ctx,
				sourceRank: rank,
				order:      order,
			}

			if !hasRegexMeta(expr) {
				rule.exact = true
				rule.prefixLen = len(expr)
				l.exactMap[expr] = append(l.exactMap[expr], rule)
				continue
			}

			re, err := regexp.Compile("^(?:" + expr + ")$")
			if err != nil {
				continue
			}
			rule.re = re
			rule.prefixLen = literalPrefixLen(expr)
			rule.stem = extractFixedStem(expr)
			if rule.stem != "" {
				l.byStem[rule.stem] = append(l.byStem[rule.stem], rule)
			} else {
				l.global = append(l.global, rule)
			}
		}
	}

	parseFC(mainFC, 0)
	parseFC(homedirsFC, 1)
	parseFC(localFC, 2)

	// Sort each bucket in reverse lookup order (highest priority first), matching
	// libselinux selabel_file precedence: local > homedirs > main, then later rule
	// in file (libselinux's file_contexts is pre-sorted general -> specific).
	sortRules := func(rules []fcRule) {
		sort.SliceStable(rules, func(i, j int) bool {
			if rules[i].sourceRank != rules[j].sourceRank {
				return rules[i].sourceRank > rules[j].sourceRank
			}
			return rules[i].order > rules[j].order
		})
	}
	for k := range l.exactMap {
		sortRules(l.exactMap[k])
	}
	for k := range l.byStem {
		sortRules(l.byStem[k])
	}
	sortRules(l.global)

	return l
}

func (l *selinuxLabeler) substitute(absPath string) string {
	for _, s := range l.subs {
		if absPath == s.src {
			return s.dst
		}
		if strings.HasPrefix(absPath, s.src+"/") {
			return s.dst + absPath[len(s.src):]
		}
	}
	return absPath
}

func (l *selinuxLabeler) lookup(absPath string, typeflag byte) (string, bool) {
	if typeflag == tar.TypeRegA {
		typeflag = tar.TypeReg
	}
	cand := l.substitute(absPath)

	// 1. Exact literal rules have highest precedence (matches libselinux exact match).
	if rules, ok := l.exactMap[cand]; ok {
		for _, r := range rules {
			if r.fileType == 0 || r.fileType == typeflag {
				if r.context == "<<none>>" {
					return "", false
				}
				return r.context, true
			}
		}
	}

	// 2. Compare best match from fixed-stem bucket vs global regex bucket by
	//    (sourceRank, order) — identical to scanning the full file_contexts in reverse.
	var best *fcRule
	consider := func(rules []fcRule) {
		for i := range rules {
			r := &rules[i]
			if best != nil && (r.sourceRank < best.sourceRank || (r.sourceRank == best.sourceRank && r.order < best.order)) {
				// Bucket is sorted descending by (sourceRank, order); can stop early.
				break
			}
			if r.fileType != 0 && r.fileType != typeflag {
				continue
			}
			if r.re.MatchString(cand) {
				best = r
				break
			}
		}
	}

	stem := firstPathSegment(cand)
	if stem != "" {
		if rules, ok := l.byStem[stem]; ok {
			consider(rules)
		}
	}
	consider(l.global)

	if best == nil || best.context == "<<none>>" {
		return "", false
	}
	return best.context, true
}

func (l *selinuxLabeler) applyToTree(tree *Tree) int {
	labeled := 0
	paths := make([]string, 0, len(tree.Nodes))
	for p := range tree.Nodes {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	for _, p := range paths {
		n := tree.Nodes[p]
		absPath := "/"
		if p != "" {
			absPath = "/" + p
		}
		if n.Group != nil {
			if n.Group.Xattrs != nil {
				if _, exists := n.Group.Xattrs[selinuxXattrName]; exists {
					continue
				}
			}
			if ctx, ok := l.lookup(absPath, tar.TypeReg); ok {
				if n.Group.Xattrs == nil {
					n.Group.Xattrs = make(map[string]string)
				}
				n.Group.Xattrs[selinuxXattrName] = ctx + "\x00"
				labeled++
			}
			continue
		}
		if n.Xattrs != nil {
			if _, exists := n.Xattrs[selinuxXattrName]; exists {
				continue
			}
		}
		if ctx, ok := l.lookup(absPath, n.Typeflag); ok {
			if n.Xattrs == nil {
				n.Xattrs = make(map[string]string)
			}
			n.Xattrs[selinuxXattrName] = ctx + "\x00"
			labeled++
		}
	}
	return labeled
}

func isFileTypeFlag(s string) bool {
	switch s {
	case "--", "-d", "-l", "-c", "-b", "-p", "-s":
		return true
	default:
		return false
	}
}

func parseFileTypeFlag(s string) byte {
	switch s {
	case "--":
		return tar.TypeReg
	case "-d":
		return tar.TypeDir
	case "-l":
		return tar.TypeSymlink
	case "-c":
		return tar.TypeChar
	case "-b":
		return tar.TypeBlock
	case "-p":
		return tar.TypeFifo
	case "-s":
		return fcTypeSocket
	default:
		return 0
	}
}

func hasRegexMeta(expr string) bool {
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '.', '*', '+', '?', '[', ']', '(', ')', '{', '}', '|', '^', '$', '\\':
			return true
		}
	}
	return false
}

func literalPrefixLen(expr string) int {
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '.', '*', '+', '?', '[', ']', '(', ')', '{', '}', '|', '^', '$', '\\':
			return i
		}
	}
	return len(expr)
}

// extractFixedStem extracts the first path component ("usr", "etc", etc.) when
// expr unambiguously requires paths starting with "/<stem>" (followed by /, (,
// or end-of-string), allowing fast O(1) bucketed lookup without changing semantics.
func extractFixedStem(expr string) string {
	if !strings.HasPrefix(expr, "/") {
		return ""
	}
	rest := expr[1:]
	end := 0
	for end < len(rest) {
		c := rest[end]
		if c == '/' || c == '(' {
			break
		}
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') || c == '_' || c == '-' {
			end++
			continue
		}
		return ""
	}
	if end == 0 {
		return ""
	}
	// If followed by '(', make sure it's an optional suffix like "/root(/.*)?"
	// rather than an alternation like "/etc(foo|bar)".
	if end < len(rest) && rest[end] == '(' {
		if !strings.HasPrefix(rest[end:], "(/") {
			return ""
		}
	}
	// Reject if top-level alternation '|' exists outside parentheses.
	depth := 0
	for i := 0; i < len(expr); i++ {
		switch expr[i] {
		case '\\':
			i++
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		case '|':
			if depth == 0 {
				return ""
			}
		}
	}
	return rest[:end]
}

func firstPathSegment(absPath string) string {
	s := strings.TrimPrefix(absPath, "/")
	if s == "" {
		return ""
	}
	if idx := strings.IndexByte(s, '/'); idx >= 0 {
		return s[:idx]
	}
	return s
}

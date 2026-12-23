package fsstream

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"testing"
)

type tarEntrySpec struct {
	hdr  tar.Header
	body []byte
}

func buildTarBytes(t *testing.T, entries []tarEntrySpec) []byte {
	t.Helper()
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for _, e := range entries {
		h := e.hdr
		if h.Typeflag == 0 {
			h.Typeflag = tar.TypeReg
		}
		if h.Typeflag == tar.TypeReg {
			h.Size = int64(len(e.body))
		}
		h.Format = tar.FormatPAX
		if err := tw.WriteHeader(&h); err != nil {
			t.Fatalf("write tar header %q: %v", h.Name, err)
		}
		if len(e.body) > 0 {
			if _, err := tw.Write(e.body); err != nil {
				t.Fatalf("write tar body %q: %v", h.Name, err)
			}
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("close tar: %v", err)
	}
	return buf.Bytes()
}

func memLayer(data []byte) LayerOpener {
	return func() (io.ReadCloser, error) {
		return io.NopCloser(bytes.NewReader(data)), nil
	}
}

func parseTarStream(t *testing.T, raw []byte) map[string]tarEntrySpec {
	t.Helper()
	out := make(map[string]tarEntrySpec)
	tr := tar.NewReader(bytes.NewReader(raw))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("read tar: %v", err)
		}
		var body []byte
		if hdr.Typeflag == tar.TypeReg && hdr.Size > 0 {
			body, err = io.ReadAll(tr)
			if err != nil {
				t.Fatalf("read body %q: %v", hdr.Name, err)
			}
		}
		out[hdr.Name] = tarEntrySpec{hdr: *hdr, body: body}
	}
}

func TestMergeLayersPreservesFullMetadataAndWhiteouts(t *testing.T) {
	// Binary security.capability payload (v2 cap_net_raw+ep, contains non-UTF-8 bytes).
	capNetRaw := string([]byte{
		0x01, 0x00, 0x00, 0x02,
		0x00, 0x20, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00,
	})
	selinuxCtx := "system_u:object_r:bin_t:s0\x00"
	largeBody := bytes.Repeat([]byte("LARGE-SPOOL-DATA-"), 512) // > 4KiB to exercise disk spool

	layer0 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "bin/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{
			hdr: tar.Header{
				Name: "bin/ping",
				Mode: 0o4755, // setuid
				Uid:  1000,
				Gid:  2000,
				PAXRecords: map[string]string{
					"SCHILY.xattr.security.capability": capNetRaw,
					"SCHILY.xattr.security.selinux":    selinuxCtx,
				},
			},
			body: largeBody,
		},
		{
			hdr: tar.Header{
				Name:     "bin/ping-hardlink",
				Typeflag: tar.TypeLink,
				Linkname: "bin/ping",
			},
		},
		{
			hdr:  tar.Header{Name: "bin/sgid-tool", Mode: 0o2755, Uid: 0, Gid: 42},
			body: []byte("sgid"),
		},
		{
			hdr: tar.Header{
				Name:     "dev/null",
				Typeflag: tar.TypeChar,
				Mode:     0o666,
				Devmajor: 1,
				Devminor: 3,
			},
		},
		{
			hdr: tar.Header{
				Name:     "dev/vda",
				Typeflag: tar.TypeBlock,
				Mode:     0o660,
				Devmajor: 253,
				Devminor: 0,
			},
		},
		{hdr: tar.Header{Name: "etc/old-dir/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "etc/old-dir/stale.conf", Mode: 0o644}, body: []byte("stale")},
		{hdr: tar.Header{Name: "etc/delete-me", Mode: 0o644}, body: []byte("gone")},
		{hdr: tar.Header{Name: "hardlink-target.txt", Mode: 0o644}, body: []byte("original-content")},
		{hdr: tar.Header{Name: "hardlink-survivor.txt", Typeflag: tar.TypeLink, Linkname: "hardlink-target.txt"}},
	})

	layer1 := buildTarBytes(t, []tarEntrySpec{
		// Delete hardlink-target.txt -> hardlink-survivor.txt MUST be promoted to TypeReg with original-content!
		{hdr: tar.Header{Name: ".wh.hardlink-target.txt", Mode: 0o644}},
		// Whiteout a file that didn't exist in layer0 (simulating cross-layer delete of parent file).
		{hdr: tar.Header{Name: "etc/.wh.parent-file", Mode: 0o644}},
		// Delete etc/delete-me.
		{hdr: tar.Header{Name: "etc/.wh.delete-me", Mode: 0o644}},
		// Opaque directory: new sibling added BEFORE .wh..wh..opq in same layer must survive!
		{hdr: tar.Header{Name: "etc/old-dir/fresh.conf", Mode: 0o644}, body: []byte("fresh")},
		{hdr: tar.Header{Name: "etc/old-dir/.wh..wh..opq", Mode: 0o644}},
	})

	openers := []LayerOpener{memLayer(layer0), memLayer(layer1)}
	tree, err := MergeLayers(openers, MergeOptions{CrossLayerWhiteouts: true})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}

	var outBuf bytes.Buffer
	if err := tree.WriteTar(openers, t.TempDir(), &outBuf); err != nil {
		t.Fatalf("WriteTar: %v", err)
	}

	got := parseTarStream(t, outBuf.Bytes())

	// 1. Check setuid + uid/gid + binary security.capability + security.selinux + spooled payload.
	ping, ok := got["bin/ping"]
	if !ok {
		t.Fatal("missing bin/ping")
	}
	if ping.hdr.Mode&0o7777 != 0o4755 || ping.hdr.Uid != 1000 || ping.hdr.Gid != 2000 {
		t.Fatalf("ping perms/ownership mismatch: mode=%#o uid=%d gid=%d", ping.hdr.Mode, ping.hdr.Uid, ping.hdr.Gid)
	}
	if ping.hdr.PAXRecords["SCHILY.xattr.security.capability"] != capNetRaw {
		t.Fatalf("security.capability mismatch")
	}
	if ping.hdr.PAXRecords["SCHILY.xattr.security.selinux"] != selinuxCtx {
		t.Fatalf("security.selinux mismatch: got %q", ping.hdr.PAXRecords["SCHILY.xattr.security.selinux"])
	}
	if !bytes.Equal(ping.body, largeBody) {
		t.Fatalf("spooled large payload mismatch (len %d vs %d)", len(ping.body), len(largeBody))
	}

	// 2. Check preserved hardlink to bin/ping.
	hl, ok := got["bin/ping-hardlink"]
	if !ok || hl.hdr.Typeflag != tar.TypeLink || hl.hdr.Linkname != "bin/ping" {
		t.Fatalf("expected hardlink bin/ping-hardlink -> bin/ping, got %+v", hl.hdr)
	}

	// 3. Check setgid.
	sgid, ok := got["bin/sgid-tool"]
	if !ok || sgid.hdr.Mode&0o7777 != 0o2755 || sgid.hdr.Gid != 42 {
		t.Fatalf("sgid mismatch: %+v", sgid.hdr)
	}

	// 4. Check char & block device nodes.
	devNull := got["dev/null"]
	if devNull.hdr.Typeflag != tar.TypeChar || devNull.hdr.Devmajor != 1 || devNull.hdr.Devminor != 3 {
		t.Fatalf("dev/null mismatch: %+v", devNull.hdr)
	}
	devVda := got["dev/vda"]
	if devVda.hdr.Typeflag != tar.TypeBlock || devVda.hdr.Devmajor != 253 || devVda.hdr.Devminor != 0 {
		t.Fatalf("dev/vda mismatch: %+v", devVda.hdr)
	}

	// 5. Check hardlink promotion after target deleted.
	surv, ok := got["hardlink-survivor.txt"]
	if !ok || surv.hdr.Typeflag != tar.TypeReg || string(surv.body) != "original-content" {
		t.Fatalf("hardlink promotion failed: type=%c body=%q", surv.hdr.Typeflag, string(surv.body))
	}
	// hardlink-target.txt became a cross-layer 0/0 char whiteout.
	whTarget, ok := got["hardlink-target.txt"]
	if !ok || whTarget.hdr.Typeflag != tar.TypeChar || whTarget.hdr.Devmajor != 0 || whTarget.hdr.Devminor != 0 {
		t.Fatalf("expected 0/0 char whiteout for hardlink-target.txt, got %+v", whTarget.hdr)
	}

	// 6. Check cross-layer whiteout for etc/parent-file.
	whParent, ok := got["etc/parent-file"]
	if !ok || whParent.hdr.Typeflag != tar.TypeChar || whParent.hdr.Devmajor != 0 || whParent.hdr.Devminor != 0 {
		t.Fatalf("expected 0/0 char whiteout for etc/parent-file, got %+v", whParent.hdr)
	}

	// 7. Check opaque directory: stale.conf removed, fresh.conf kept, trusted.overlay.opaque=y set.
	if _, staleExists := got["etc/old-dir/stale.conf"]; staleExists {
		t.Fatal("stale.conf should have been removed by .wh..wh..opq")
	}
	if fresh, ok := got["etc/old-dir/fresh.conf"]; !ok || string(fresh.body) != "fresh" {
		t.Fatalf("fresh.conf in same layer as .wh..wh..opq should survive, got %+v", fresh)
	}
	oldDir, ok := got["etc/old-dir/"]
	if !ok || oldDir.hdr.PAXRecords["SCHILY.xattr.trusted.overlay.opaque"] != "y" {
		t.Fatalf("expected trusted.overlay.opaque=y on etc/old-dir/, got %+v", oldDir.hdr.PAXRecords)
	}
}

func TestBaseLayerEliminatesInternalWhiteouts(t *testing.T) {
	l0 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "tmp/a.txt", Mode: 0o644}, body: []byte("temp")},
	})
	l1 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "tmp/.wh.a.txt", Mode: 0o644}},
	})
	openers := []LayerOpener{memLayer(l0), memLayer(l1)}
	tree, err := MergeLayers(openers, MergeOptions{CrossLayerWhiteouts: false})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}
	var out bytes.Buffer
	if err := tree.WriteTar(openers, t.TempDir(), &out); err != nil {
		t.Fatalf("WriteTar: %v", err)
	}
	got := parseTarStream(t, out.Bytes())
	if _, exists := got["tmp/a.txt"]; exists {
		t.Fatal("base layer should not emit 0/0 whiteout for deleted internal file")
	}
}

func TestDetectGuestInitAndApplyDefaults(t *testing.T) {
	l0 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: ".dockerenv", Mode: 0o644}},
		{hdr: tar.Header{Name: "usr/sbin/policy-rc.d", Mode: 0o755}, body: []byte("#!/bin/sh\nexit 101\n")},
		{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
		{hdr: tar.Header{Name: "sbin/init", Typeflag: tar.TypeSymlink, Linkname: "/usr/lib/systemd/systemd"}},
		{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
		{hdr: tar.Header{Name: "usr/lib/systemd/system/sshd.service", Mode: 0o644}},
		{hdr: tar.Header{Name: "etc/ssh/sshd_config.d/", Typeflag: tar.TypeDir, Mode: 0o755}},
	})
	openers := []LayerOpener{memLayer(l0)}
	tree, err := MergeLayers(openers, MergeOptions{})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}
	res, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{
		Hostname:         "test-vm",
		Console:          "ttyS0",
		SSHAuthorizedKey: "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest test@dqd",
	})
	if err != nil {
		t.Fatalf("ApplyGuestDefaults: %v", err)
	}
	if res.InitKind != InitSystemd || res.InitPath != "/sbin/init" {
		t.Fatalf("got kind=%q init=%q, want systemd /sbin/init", res.InitKind, res.InitPath)
	}
	if _, exists := tree.Nodes[".dockerenv"]; exists {
		t.Fatal(".dockerenv was not stripped")
	}
	if _, exists := tree.Nodes["usr/sbin/policy-rc.d"]; exists {
		t.Fatal("policy-rc.d was not stripped")
	}
	if _, exists := tree.Nodes["root/.ssh/authorized_keys"]; !exists {
		t.Fatal("authorized_keys not injected")
	}
	if _, exists := tree.Nodes["etc/ssh/sshd_config.d/99-dqd.conf"]; !exists {
		t.Fatal("sshd drop-in not injected")
	}
}

func TestAutoEnableContainerdService(t *testing.T) {
	l0 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
		{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
		{hdr: tar.Header{Name: "usr/local/lib/systemd/system/containerd.service", Mode: 0o644}},
	})
	openers := []LayerOpener{memLayer(l0)}
	tree, err := MergeLayers(openers, MergeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{Hostname: "k8s"}); err != nil {
		t.Fatal(err)
	}
	ln := tree.Nodes["etc/systemd/system/multi-user.target.wants/containerd.service"]
	if ln == nil || ln.Typeflag != tar.TypeSymlink || ln.Linkname != "/usr/local/lib/systemd/system/containerd.service" {
		t.Fatalf("expected containerd.service auto-enabled, got %+v", ln)
	}
}

func TestMergedUsrSymlinkResolution(t *testing.T) {
	l0 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "usr/lib/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "lib", Typeflag: tar.TypeSymlink, Linkname: "usr/lib"}},
	})
	l1 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "lib/modules/6.8.0/modules.dep", Mode: 0o644}, body: []byte("a.ko:\n")},
	})
	openers := []LayerOpener{memLayer(l0), memLayer(l1)}
	tree, err := MergeLayers(openers, MergeOptions{})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}
	if _, ok := tree.Nodes["usr/lib/modules/6.8.0/modules.dep"]; !ok {
		t.Fatalf("expected lib/modules/... to resolve under usr/lib/modules/..., nodes=%v", tree.Nodes)
	}
	if _, bad := tree.Nodes["lib/modules/6.8.0/modules.dep"]; bad {
		t.Fatal("must not leave child node under symlink lib")
	}
	if tree.Nodes["lib"].Typeflag != tar.TypeSymlink {
		t.Fatalf("lib must remain a symlink, got %c", tree.Nodes["lib"].Typeflag)
	}
	if !tree.StripPath("/lib/modules/6.8.0") {
		t.Fatal("StripPath(/lib/modules/6.8.0) should resolve merged-usr symlink and strip usr/lib/modules/6.8.0")
	}
	if _, exists := tree.Nodes["usr/lib/modules/6.8.0/modules.dep"]; exists {
		t.Fatal("usr/lib/modules/6.8.0/modules.dep was not stripped via /lib symlink")
	}
	if err := tree.PutFileUntracked("/tmp/transient", []byte("x"), 0o644); err != nil {
		t.Fatalf("PutFileUntracked: %v", err)
	}
	if len(tree.InjectedPaths) != 0 {
		t.Fatalf("PutFileUntracked must not pollute InjectedPaths, got %v", tree.InjectedPaths)
	}
}

func TestOpaqueXattrPreservedAcrossLaterLayers(t *testing.T) {
	l0 := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "etc/app/", Typeflag: tar.TypeDir, Mode: 0o755}},
		{hdr: tar.Header{Name: "etc/app/.wh..wh..opq", Mode: 0o644}},
		{hdr: tar.Header{Name: "etc/app/v1.conf", Mode: 0o644}, body: []byte("v1")},
	})
	l1 := buildTarBytes(t, []tarEntrySpec{
		// Later layer updates etc/app directory header (e.g. mtime/mode change).
		{hdr: tar.Header{Name: "etc/app/", Typeflag: tar.TypeDir, Mode: 0o750}},
		{hdr: tar.Header{Name: "etc/app/v2.conf", Mode: 0o644}, body: []byte("v2")},
	})
	openers := []LayerOpener{memLayer(l0), memLayer(l1)}
	tree, err := MergeLayers(openers, MergeOptions{CrossLayerWhiteouts: true})
	if err != nil {
		t.Fatalf("MergeLayers: %v", err)
	}
	n := tree.Nodes["etc/app"]
	if n == nil || n.Xattrs[overlayOpaqueXattr] != "y" {
		t.Fatalf("expected trusted.overlay.opaque=y preserved after later layer dir update, got %+v", n)
	}
	if n.Mode&0o777 != 0o750 {
		t.Fatalf("expected updated dir mode 0750, got %#o", n.Mode)
	}
}

func TestSystemdResolvedDeclarativeInjection(t *testing.T) {
	t.Run("strips_empty_stub_and_configures_stub_free_resolved", func(t *testing.T) {
		l0 := buildTarBytes(t, []tarEntrySpec{
			{hdr: tar.Header{Name: "etc/resolv.conf", Mode: 0o644}}, // 0-byte Docker stub
			{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-networkd.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-resolved.service", Mode: 0o644}},
		})
		openers := []LayerOpener{memLayer(l0)}
		tree, err := MergeLayers(openers, MergeOptions{})
		if err != nil {
			t.Fatalf("MergeLayers: %v", err)
		}
		res, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{Hostname: "u24"})
		if err != nil {
			t.Fatalf("ApplyGuestDefaults: %v", err)
		}
		if len(res.Warnings) != 0 {
			t.Fatalf("unexpected warnings: %v", res.Warnings)
		}
		rn := tree.Nodes["etc/resolv.conf"]
		if rn == nil || rn.Typeflag != tar.TypeSymlink || rn.Linkname != "../run/systemd/resolve/resolv.conf" {
			t.Fatalf("expected /etc/resolv.conf symlink to upstream resolv.conf, got %+v", rn)
		}
		if ln := tree.Nodes["etc/systemd/system/sysinit.target.wants/systemd-resolved.service"]; ln == nil || ln.Typeflag != tar.TypeSymlink {
			t.Fatalf("expected sysinit.target.wants/systemd-resolved.service symlink, got %+v", ln)
		}
		netUnit := tree.Nodes["etc/systemd/network/90-dqd-dhcp.network"]
		if netUnit == nil || !bytes.Contains(netUnit.Group.Payload.Inline, []byte("!eth1")) {
			t.Fatalf("expected 90-dqd-dhcp.network excluding !eth1 for dual-NIC clusters, got %+v", netUnit)
		}
		if ln := tree.Nodes["etc/systemd/system/dbus-org.freedesktop.resolve1.service"]; ln == nil || ln.Typeflag != tar.TypeSymlink {
			t.Fatalf("expected dbus-org.freedesktop.resolve1.service alias symlink, got %+v", ln)
		}
		dropIn := tree.Nodes["etc/systemd/resolved.conf.d/10-dqd.conf"]
		if dropIn == nil || !bytes.Contains(dropIn.Group.Payload.Inline, []byte("DNSStubListener=no")) {
			t.Fatalf("expected DNSStubListener=no drop-in, got %+v", dropIn)
		}
		tmpf := tree.Nodes["etc/tmpfiles.d/systemd-resolve.conf"]
		if tmpf == nil || !bytes.Contains(tmpf.Group.Payload.Inline, []byte("../run/systemd/resolve/resolv.conf")) {
			t.Fatalf("expected tmpfiles.d/systemd-resolve.conf override, got %+v", tmpf)
		}
	})

	t.Run("redirects_existing_stub_resolv_symlink", func(t *testing.T) {
		l0 := buildTarBytes(t, []tarEntrySpec{
			{hdr: tar.Header{Name: "etc/resolv.conf", Typeflag: tar.TypeSymlink, Linkname: "../run/systemd/resolve/stub-resolv.conf"}},
			{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-networkd.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-resolved.service", Mode: 0o644}},
		})
		openers := []LayerOpener{memLayer(l0)}
		tree, err := MergeLayers(openers, MergeOptions{})
		if err != nil {
			t.Fatalf("MergeLayers: %v", err)
		}
		if _, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{Hostname: "u22"}); err != nil {
			t.Fatalf("ApplyGuestDefaults: %v", err)
		}
		rn := tree.Nodes["etc/resolv.conf"]
		if rn == nil || rn.Typeflag != tar.TypeSymlink || rn.Linkname != "../run/systemd/resolve/resolv.conf" {
			t.Fatalf("expected stub-resolv.conf symlink redirected to resolv.conf, got %+v", rn)
		}
	})

	t.Run("preserves_non_empty_custom_resolv_conf", func(t *testing.T) {
		custom := []byte("nameserver 192.0.2.53\n")
		l0 := buildTarBytes(t, []tarEntrySpec{
			{hdr: tar.Header{Name: "etc/resolv.conf", Mode: 0o644}, body: custom},
			{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-networkd.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-resolved.service", Mode: 0o644}},
		})
		openers := []LayerOpener{memLayer(l0)}
		tree, err := MergeLayers(openers, MergeOptions{})
		if err != nil {
			t.Fatalf("MergeLayers: %v", err)
		}
		if _, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{Hostname: "custom"}); err != nil {
			t.Fatalf("ApplyGuestDefaults: %v", err)
		}
		rn := tree.Nodes["etc/resolv.conf"]
		if rn == nil || rn.Typeflag != tar.TypeReg || !bytes.Equal(rn.Group.Payload.Inline, custom) {
			t.Fatalf("expected custom /etc/resolv.conf preserved, got %+v", rn)
		}
		tmpf := tree.Nodes["etc/tmpfiles.d/systemd-resolve.conf"]
		if tmpf == nil || bytes.Contains(tmpf.Group.Payload.Inline, []byte("L!")) {
			t.Fatalf("expected non-clobbering tmpfiles.d/systemd-resolve.conf, got %+v", tmpf)
		}
	})

	t.Run("warns_when_networkd_enabled_without_resolved_or_static_resolv", func(t *testing.T) {
		l0 := buildTarBytes(t, []tarEntrySpec{
			{hdr: tar.Header{Name: "etc/resolv.conf", Mode: 0o644}}, // 0-byte Docker stub
			{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-networkd.service", Mode: 0o644}},
		})
		openers := []LayerOpener{memLayer(l0)}
		tree, err := MergeLayers(openers, MergeOptions{})
		if err != nil {
			t.Fatalf("MergeLayers: %v", err)
		}
		res, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{Hostname: "minimal"})
		if err != nil {
			t.Fatalf("ApplyGuestDefaults: %v", err)
		}
		if _, exists := tree.Nodes["etc/resolv.conf"]; exists {
			t.Fatal("expected 0-byte /etc/resolv.conf stub to be stripped")
		}
		if len(res.Warnings) == 0 {
			t.Fatal("expected warning when systemd-networkd is enabled without systemd-resolved or static /etc/resolv.conf")
		}
	})

	t.Run("no_warning_when_networkmanager_or_static_resolv_present", func(t *testing.T) {
		l0 := buildTarBytes(t, []tarEntrySpec{
			{hdr: tar.Header{Name: "etc/resolv.conf", Mode: 0o644}}, // 0-byte Docker stub
			{hdr: tar.Header{Name: "usr/lib/systemd/systemd", Mode: 0o755}, body: []byte("systemd")},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/serial-getty@.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/systemd-networkd.service", Mode: 0o644}},
			{hdr: tar.Header{Name: "usr/lib/systemd/system/NetworkManager.service", Mode: 0o644}},
		})
		openers := []LayerOpener{memLayer(l0)}
		tree, err := MergeLayers(openers, MergeOptions{})
		if err != nil {
			t.Fatalf("MergeLayers: %v", err)
		}
		res, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{Hostname: "nm"})
		if err != nil {
			t.Fatalf("ApplyGuestDefaults: %v", err)
		}
		if len(res.Warnings) != 0 {
			t.Fatalf("unexpected warning when NetworkManager is present: %v", res.Warnings)
		}
	})
}



package fsstream

import (
	"archive/tar"
	"testing"
)

func TestInjectUpstartDefaultsRestoresInitctl(t *testing.T) {
	layer := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: "etc/init/tty1.conf", Mode: 0o644}, body: []byte("exec /sbin/getty tty1\n")},
		{hdr: tar.Header{Name: "sbin/init", Mode: 0o755}, body: []byte("UPSTART-INIT")},
		{hdr: tar.Header{Name: "sbin/initctl", Mode: 0o755}, body: []byte("#!/bin/sh\nexit 0\n")},
		{hdr: tar.Header{Name: "sbin/initctl.distrib", Mode: 0o755}, body: []byte("REAL-INITCTL-ELF")},
		{hdr: tar.Header{Name: "etc/ssh/sshd_config", Mode: 0o644}, body: []byte("Port 22\n")},
		{hdr: tar.Header{Name: "etc/ssh/sshd_not_to_be_run", Mode: 0o644}, body: nil},
	})
	openers := []LayerOpener{memLayer(layer)}
	tree, err := MergeLayers(openers, MergeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	res, err := ApplyGuestDefaults(tree, openers, GuestInjectConfig{
		Hostname:         "ubuntu12-04",
		Console:          "ttyS0",
		SSHAuthorizedKey: "ecdsa-sha2-nistp256 AAAAtest default@dqd",
	})
	if err != nil {
		t.Fatal(err)
	}
	if res.InitKind != InitUpstart {
		t.Fatalf("InitKind = %q, want %q", res.InitKind, InitUpstart)
	}
	if _, exists := tree.Nodes["sbin/initctl.distrib"]; exists {
		t.Fatalf("expected sbin/initctl.distrib removed after restore")
	}
	if _, exists := tree.Nodes["etc/ssh/sshd_not_to_be_run"]; exists {
		t.Fatalf("expected etc/ssh/sshd_not_to_be_run stripped")
	}
	files, err := tree.ReadFiles(openers, func(p string, _ *Node) bool {
		return p == "sbin/initctl" || p == "etc/init/ttyS0.conf" || p == "etc/network/interfaces"
	})
	if err != nil {
		t.Fatal(err)
	}
	if string(files["sbin/initctl"]) != "REAL-INITCTL-ELF" {
		t.Fatalf("restored /sbin/initctl = %q, want REAL-INITCTL-ELF", string(files["sbin/initctl"]))
	}
	if len(files["etc/init/ttyS0.conf"]) == 0 || len(files["etc/network/interfaces"]) == 0 {
		t.Fatalf("missing injected Upstart ttyS0.conf or network/interfaces")
	}
}

func TestApplySELinuxPrelabelPreservesExplicitAndStripsAutorelabel(t *testing.T) {
	selinuxCfg := "SELINUX=enforcing\nSELINUXTYPE=targeted\n"
	subsDist := "/sbin /usr/sbin\n/bin /usr/bin\n"
	mainFC := `
/.*	system_u:object_r:default_t:s0
/	-d	system_u:object_r:root_t:s0
/etc(/.*)?	system_u:object_r:etc_t:s0
/etc/shadow	--	system_u:object_r:shadow_t:s0
/usr/sbin(/.*)?	system_u:object_r:bin_t:s0
/usr/sbin/sshd	--	system_u:object_r:sshd_exec_t:s0
/root(/.*)?	system_u:object_r:admin_home_t:s0
/root/\.ssh(/.*)?	system_u:object_r:ssh_home_t:s0
/tmp/.*	<<none>>
`
	layer := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: ".autorelabel", Mode: 0o644}},
		{hdr: tar.Header{Name: "etc/selinux/config", Mode: 0o644}, body: []byte(selinuxCfg)},
		{hdr: tar.Header{Name: "etc/selinux/targeted/contexts/files/file_contexts.subs_dist", Mode: 0o644}, body: []byte(subsDist)},
		{hdr: tar.Header{Name: "etc/selinux/targeted/contexts/files/file_contexts", Mode: 0o644}, body: []byte(mainFC)},
		{hdr: tar.Header{Name: "etc/shadow", Mode: 0o600}, body: []byte("root::0:0:::\n")},
		{hdr: tar.Header{Name: "etc/custom", Mode: 0o644, PAXRecords: map[string]string{
			"SCHILY.xattr.security.selinux": "system_u:object_r:custom_keep_t:s0\x00",
		}}, body: []byte("keep")},
		{hdr: tar.Header{Name: "sbin/sshd", Mode: 0o755}, body: []byte("SSHD")},
		{hdr: tar.Header{Name: "root/.ssh/authorized_keys", Mode: 0o600}, body: []byte("key")},
		{hdr: tar.Header{Name: "tmp/scratch", Mode: 0o644}, body: []byte("x")},
	})
	openers := []LayerOpener{memLayer(layer)}
	tree, err := MergeLayers(openers, MergeOptions{})
	if err != nil {
		t.Fatal(err)
	}

	res, err := ApplySELinuxPrelabel(tree, openers)
	if err != nil {
		t.Fatal(err)
	}
	if !res.HasAutorelabel || !res.Prelabelled || res.SELinuxMode != "enforcing" {
		t.Fatalf("unexpected prelabel result: %+v", res)
	}
	if _, exists := tree.Nodes[".autorelabel"]; exists {
		t.Fatalf("expected /.autorelabel stripped")
	}

	want := map[string]string{
		"":                         "system_u:object_r:root_t:s0\x00",
		"etc/shadow":               "system_u:object_r:shadow_t:s0\x00",
		"etc/custom":               "system_u:object_r:custom_keep_t:s0\x00",
		"sbin/sshd":                "system_u:object_r:sshd_exec_t:s0\x00", // via /sbin -> /usr/sbin substitution
		"root/.ssh/authorized_keys": "system_u:object_r:ssh_home_t:s0\x00",
	}
	for p, wantCtx := range want {
		n := tree.Nodes[p]
		if n == nil {
			t.Fatalf("missing node %q", p)
		}
		var got string
		if n.Group != nil {
			got = n.Group.Xattrs[selinuxXattrName]
		} else {
			got = n.Xattrs[selinuxXattrName]
		}
		if got != wantCtx {
			t.Errorf("node %q security.selinux = %q, want %q", p, got, wantCtx)
		}
	}
	if got := tree.Nodes["tmp/scratch"].Group.Xattrs[selinuxXattrName]; got != "" {
		t.Errorf("expected <<none>> path /tmp/scratch unlabeled, got %q", got)
	}
}

func TestSELinuxSocketRuleAndDeterministicHardlinkLabeling(t *testing.T) {
	selinuxCfg := "SELINUX=enforcing\nSELINUXTYPE=targeted\n"
	mainFC := `
/.*	system_u:object_r:default_t:s0
/run/app	-s	system_u:object_r:sock_only_t:s0
/a_first	--	system_u:object_r:first_t:s0
/z_second	--	system_u:object_r:second_t:s0
`
	layer := buildTarBytes(t, []tarEntrySpec{
		{hdr: tar.Header{Name: ".autorelabel", Mode: 0o644}},
		{hdr: tar.Header{Name: "etc/selinux/config", Mode: 0o644}, body: []byte(selinuxCfg)},
		{hdr: tar.Header{Name: "etc/selinux/targeted/contexts/files/file_contexts", Mode: 0o644}, body: []byte(mainFC)},
		{hdr: tar.Header{Name: "run/app", Mode: 0o644}, body: []byte("regular-file")},
		{hdr: tar.Header{Name: "a_first", Mode: 0o644}, body: []byte("shared")},
		{hdr: tar.Header{Name: "z_second", Typeflag: tar.TypeLink, Linkname: "a_first"}},
	})
	openers := []LayerOpener{memLayer(layer)}

	// Run multiple times to ensure lexicographical ordering eliminates Go map randomness.
	for i := 0; i < 8; i++ {
		tree, err := MergeLayers(openers, MergeOptions{})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := ApplySELinuxPrelabel(tree, openers); err != nil {
			t.Fatal(err)
		}
		if got := tree.Nodes["run/app"].Group.Xattrs[selinuxXattrName]; got != "system_u:object_r:default_t:s0\x00" {
			t.Fatalf("iter %d: -s socket rule erroneously matched regular file /run/app: got %q", i, got)
		}
		if got := tree.Nodes["a_first"].Group.Xattrs[selinuxXattrName]; got != "system_u:object_r:first_t:s0\x00" {
			t.Fatalf("iter %d: hardlink group got non-deterministic label %q, want first_t", i, got)
		}
	}
}

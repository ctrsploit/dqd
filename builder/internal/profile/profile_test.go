package profile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestBuiltinProfilesRenderCleanly(t *testing.T) {
	names, err := ListBuiltins()
	if err != nil {
		t.Fatalf("ListBuiltins: %v", err)
	}
	if len(names) < 5 {
		t.Fatalf("expected at least 5 built-in profiles, got %v", names)
	}
	for _, name := range names {
		p, err := Load(name)
		if err != nil {
			t.Fatalf("Load(%q): %v", name, err)
		}
		df, err := RenderDockerfile(p, RenderOptions{
			SSHPubKey:     "ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAITest test@dqd",
			ExtraPackages: []string{"curl"},
		})
		if err != nil {
			t.Fatalf("RenderDockerfile(%q): %v", name, err)
		}
		for _, want := range []string{"FROM ${BASE_IMAGE}", "ARG TARGETARCH=amd64", "curl", "authorized_keys"} {
			if !strings.Contains(df, want) {
				t.Fatalf("profile %q Dockerfile missing %q:\n%s", name, want, df)
			}
		}
	}
}

func TestLoadCustomProfileFile(t *testing.T) {
	pFile := filepath.Join(t.TempDir(), "custom.json")
	body := `{
  "name": "custom-ubuntu",
  "base_image": "ubuntu:24.04",
  "package_manager": "apt",
  "packages": ["linux-image-virtual", "systemd", "openssh-server"]
}`
	if err := os.WriteFile(pFile, []byte(body), 0o644); err != nil {
		t.Fatalf("write custom profile: %v", err)
	}
	p, err := Load(pFile)
	if err != nil {
		t.Fatalf("Load custom: %v", err)
	}
	df, err := RenderDockerfile(p, RenderOptions{BaseImage: "ubuntu:22.04", Hostname: "my-vm"})
	if err != nil {
		t.Fatalf("RenderDockerfile custom: %v", err)
	}
	if !strings.Contains(df, "ARG BASE_IMAGE=ubuntu:22.04") || !strings.Contains(df, "ARG HOSTNAME=my-vm") {
		t.Fatalf("overrides not applied:\n%s", df)
	}

	if _, err := RenderDockerfile(p, RenderOptions{Hostname: "bad\nRUN evil"}); err == nil {
		t.Fatalf("expected error for newline in hostname")
	}
	if _, err := RenderDockerfile(p, RenderOptions{ExtraPackages: []string{"curl; rm -rf /"}}); err == nil {
		t.Fatalf("expected error for invalid package name")
	}
}

// Package dqdpaths resolves the CLI's cache and config directories.
//
// Both honor environment overrides (DQD_CACHE / DQD_CONFIG) so tests
// can point them at temp directories.
package dqdpaths

import (
	"os"
	"path/filepath"
)

// StateDirName is the ~/.cache and ~/.config subdirectory for this
// build (default "dqd"). The assembling binary sets it once at startup
// via cli.Identity so downstream CLIs get isolated state directories.
var StateDirName = "dqd"

// CacheDir returns ~/.cache/<StateDirName> (or $DQD_CACHE).
func CacheDir() (string, error) {
	if dir := os.Getenv("DQD_CACHE"); dir != "" {
		return dir, nil
	}
	base, err := os.UserCacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, StateDirName), nil
}

// ConfigDir returns ~/.config/dqd (or $DQD_CONFIG).
func ConfigDir() (string, error) {
	if dir := os.Getenv("DQD_CONFIG"); dir != "" {
		return dir, nil
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, StateDirName), nil
}

// TreeCacheDir is where the embedded snapshot is materialized.
func TreeCacheDir() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "tree"), nil
}

// RemoteCacheDir is where user-opted remote configs are stored.
func RemoteCacheDir() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "remote"), nil
}

// RemoteCatalogPath is where the fetched remote catalog.json is cached.
func RemoteCatalogPath() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "catalog-remote.json"), nil
}

// RemoteCatalogMetaPath stores cache metadata (ETag, timestamps, source ref,
// embedded commit) alongside RemoteCatalogPath.
func RemoteCatalogMetaPath() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "catalog-remote.meta.json"), nil
}

// KeysDir is where the embedded dqd SSH key pair is materialized.
func KeysDir() (string, error) {
	dir, err := ConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "keys"), nil
}

// StateDir returns the persistent writable VM state directory for one compose
// project (<CacheDir>/state/<project>), holding dqd-root-rw.qcow2, snapshots/,
// and generated compose override files.
func StateDir(project string) (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "state", project), nil
}

// KernelCacheDir returns the host cache directory for extracted vmlinux debug
// binaries and named/cached Kernel Bundles (<CacheDir>/kernels).
func KernelCacheDir() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "kernels"), nil
}

// RuntimeCacheDir returns the host cache directory for pulled v2 runtime OCI
// layouts used by `dqd builder vm` (<CacheDir>/runtime).
func RuntimeCacheDir() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "runtime"), nil
}

// WorkTmpDir returns the scratch root under CacheDir (<CacheDir>/.tmp) for
// container-forwarded kernel/builder workflows, avoiding small tmpfs /tmp
// ENOSPC and Snap Docker /tmp bind-mount restrictions while honoring DQD_CACHE.
func WorkTmpDir() (string, error) {
	dir, err := CacheDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, ".tmp"), nil
}

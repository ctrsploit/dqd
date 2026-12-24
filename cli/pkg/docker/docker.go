// Package docker wraps the docker CLI for read-only queries.
//
// The CLI shells out (rather than using the Docker SDK) deliberately:
// docker — and docker compose — are hard prerequisites for running
// dqd environments anyway, and the JSON formats consumed here are
// stable `--format '{{json .}}'` output.
package docker

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os/exec"
	"strings"
)

// Labels used by docker compose on every container it manages.
const (
	ProjectLabel = "com.docker.compose.project"
	ServiceLabel = "com.docker.compose.service"
)

// Container is one `docker ps` row.
type Container struct {
	ID      string
	Name    string
	Image   string
	State   string // running / exited / ...
	Status  string // human status incl. uptime
	Ports   string
	Project string // compose project label
	Service string // compose service label
}

type psRow struct {
	ID     string `json:"ID"`
	Names  string `json:"Names"`
	Image  string `json:"Image"`
	State  string `json:"State"`
	Status string `json:"Status"`
	Ports  string `json:"Ports"`
	Labels string `json:"Labels"`
}

// PS lists containers (running only, or all). It returns an error if
// the docker CLI is unavailable.
func PS(ctx context.Context, all bool) ([]Container, error) {
	args := []string{"ps", "--format", "{{json .}}"}
	if all {
		args = append(args, "-a")
	}
	out, err := exec.CommandContext(ctx, "docker", args...).Output()
	if err != nil {
		return nil, fmt.Errorf("docker ps: %w", err)
	}
	var containers []Container
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if line == "" {
			continue
		}
		var row psRow
		if err := json.Unmarshal([]byte(line), &row); err != nil {
			return nil, fmt.Errorf("docker ps: parse %q: %w", line, err)
		}
		c := Container{
			ID: row.ID, Name: firstName(row.Names), Image: row.Image,
			State: row.State, Status: row.Status, Ports: row.Ports,
		}
		for _, kv := range strings.Split(row.Labels, ",") {
			key, value, ok := strings.Cut(kv, "=")
			if !ok {
				continue
			}
			switch key {
			case ProjectLabel:
				c.Project = value
			case ServiceLabel:
				c.Service = value
			}
		}
		containers = append(containers, c)
	}
	return containers, nil
}

// RunningByProject returns running containers grouped by compose
// project name.
func RunningByProject(ctx context.Context) (map[string][]Container, error) {
	containers, err := PS(ctx, false)
	if err != nil {
		return nil, err
	}
	m := map[string][]Container{}
	for _, c := range containers {
		if c.Project != "" {
			m[c.Project] = append(m[c.Project], c)
		}
	}
	return m, nil
}

// HostPort returns the actual published host port for a container's
// containerPort, e.g. PortOf("dqd-vm-1", "22") -> "24040".
func HostPort(ctx context.Context, container, containerPort string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "port", container, containerPort).Output()
	if err != nil {
		return "", fmt.Errorf("docker port %s %s: %w", container, containerPort, err)
	}
	line := strings.TrimSpace(string(out))
	if line == "" {
		return "", fmt.Errorf("container %s publishes no port %s", container, containerPort)
	}
	// lines look like "0.0.0.0:24040" or "[::]:24040"; the host port
	// is the part after the last colon on the first line
	first := strings.SplitN(line, "\n", 2)[0]
	i := strings.LastIndex(first, ":")
	if i < 0 {
		return "", fmt.Errorf("docker port %s %s: unexpected output %q", container, containerPort, first)
	}
	return first[i+1:], nil
}

// PickServiceContainer chooses the container a user means when they
// SSH into an environment: the `vm` service, else `master`, else the
// first sorted container name.
func PickServiceContainer(containers []Container) *Container {
	if len(containers) == 0 {
		return nil
	}
	for _, suffix := range []string{"-vm-1", "-master-1"} {
		for i := range containers {
			if strings.HasSuffix(containers[i].Name, suffix) {
				return &containers[i]
			}
		}
	}
	first := containers[0]
	return &first
}

// PickNamedService selects the container matching a specific compose service
// name (e.g. "master" or "worker" inside a multi-node cluster project).
func PickNamedService(containers []Container, service string) *Container {
	if service == "" {
		return PickServiceContainer(containers)
	}
	for i := range containers {
		if containers[i].Service == service {
			return &containers[i]
		}
	}
	suffix := "-" + service + "-1"
	for i := range containers {
		if strings.HasSuffix(containers[i].Name, suffix) {
			return &containers[i]
		}
	}
	return nil
}

func firstName(names string) string {
	return strings.SplitN(names, ",", 2)[0]
}

// StopContainer stops one container quickly (-t 2).
func StopContainer(ctx context.Context, container string) error {
	if out, err := exec.CommandContext(ctx, "docker", "stop", "-t", "2", container).CombinedOutput(); err != nil {
		return fmt.Errorf("docker stop %s: %w (%s)", container, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// StartContainer starts one existing stopped container.
func StartContainer(ctx context.Context, container string) error {
	if out, err := exec.CommandContext(ctx, "docker", "start", container).CombinedOutput(); err != nil {
		return fmt.Errorf("docker start %s: %w (%s)", container, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// CopyFrom copies a file or directory from a container into a host path via `docker cp`.
func CopyFrom(ctx context.Context, container, srcPath, dstPath string) error {
	if out, err := exec.CommandContext(ctx, "docker", "cp", container+":"+srcPath, dstPath).CombinedOutput(); err != nil {
		return fmt.Errorf("docker cp %s:%s %s: %w (%s)", container, srcPath, dstPath, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// ReadFile reads a single file from a container via `docker cp <ctr>:<path> -`
// without requiring any shell or helper binaries inside the container.
func ReadFile(ctx context.Context, container, srcPath string) ([]byte, error) {
	out, err := exec.CommandContext(ctx, "docker", "cp", container+":"+srcPath, "-").Output()
	if err != nil {
		return nil, fmt.Errorf("docker cp %s:%s -: %w", container, srcPath, err)
	}
	tr := tar.NewReader(bytes.NewReader(out))
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil, fmt.Errorf("file %s not found in docker cp archive", srcPath)
		}
		if err != nil {
			return nil, err
		}
		if hdr.Typeflag == tar.TypeReg || hdr.Typeflag == tar.TypeRegA {
			return io.ReadAll(tr)
		}
	}
}

// ImageID returns the local Docker image ID (sha256:...) for ref, or an error
// if the image is not present in the local Docker daemon.
func ImageID(ctx context.Context, ref string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "image", "inspect", "--format", "{{.Id}}", ref).Output()
	if err != nil {
		return "", fmt.Errorf("docker image inspect %s: %w", ref, err)
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", fmt.Errorf("docker image inspect %s: empty image id", ref)
	}
	return id, nil
}

// PullImage pulls ref via `docker pull`, streaming output to stdout/stderr.
func PullImage(ctx context.Context, ref string, stdout, stderr io.Writer) error {
	cmd := exec.CommandContext(ctx, "docker", "pull", ref)
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("docker pull %s: %w", ref, err)
	}
	return nil
}

// CreateContainer creates a stopped container from ref (without starting it) so
// files can be extracted via `docker cp`. Falls back to supplying a dummy Cmd
// for FROM-scratch images that omit Cmd/Entrypoint.
func CreateContainer(ctx context.Context, ref string) (string, error) {
	out, err := exec.CommandContext(ctx, "docker", "create", ref).CombinedOutput()
	if err != nil {
		out2, err2 := exec.CommandContext(ctx, "docker", "create", ref, "/dqd-kernel").CombinedOutput()
		if err2 != nil {
			return "", fmt.Errorf("docker create %s: %w (%s)", ref, err, strings.TrimSpace(string(out)))
		}
		out = out2
	}
	id := strings.TrimSpace(string(out))
	if id == "" {
		return "", fmt.Errorf("docker create %s: empty container id", ref)
	}
	return id, nil
}

// RemoveContainer forcefully removes a container by ID or name.
func RemoveContainer(ctx context.Context, container string) error {
	if out, err := exec.CommandContext(ctx, "docker", "rm", "-f", container).CombinedOutput(); err != nil {
		return fmt.Errorf("docker rm -f %s: %w (%s)", container, err, strings.TrimSpace(string(out)))
	}
	return nil
}

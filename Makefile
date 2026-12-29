.PHONY: help env ci ctr vm dqd smoke push push-ctr push-dqd clean preclean post-clean all dbg check-ssh-ports generate_ssh_config cli generate-catalog check-catalog

# ------------------------------------------------------------------------------
# Config
# ------------------------------------------------------------------------------
REGISTRY ?= ghcr.io
NAMESPACE ?= ctrsploit
DEBUG ?= false
VM_PASSWORD ?= root
KERNEL ?= true
SIZE ?= 10G
# Extra kernel cmdline args appended to the generated one at d2vm convert
# time (e.g. "nosmep nosmap noibt"). Empty by default = current behavior.
APPEND_TO_CMDLINE ?=
TIME_STATS ?= 1
PUSH_RETRIES ?= 3
PUSH_RETRY_DELAY ?= 10
BUILDER ?= v1
V2_ARCH ?= amd64
V2_RUNTIME_ARCH ?=
DQD_BUILDER_IMAGE ?= dqd-builder:local
DQD_V2_RUNTIME_NAMESPACE ?= ctrsploit
DQD_V2_RUNTIME_IMAGE ?= $(REGISTRY)/$(DQD_V2_RUNTIME_NAMESPACE)/dqd:ctr_v2.0.4
CI_SMOKE_ENABLE ?= 1
CI_SMOKE_MODE ?= auto

# ------------------------------------------------------------------------------
# Toolchain location
# ------------------------------------------------------------------------------
# Directory of this Makefile (no trailing slash). Toolchain assets
# (script/, cli/, dqd/workspace) resolve relative to it, while
# environment paths and generated artifacts resolve relative to the
# invocation directory ($(CURDIR)). This lets a sibling repository
# (e.g. a private dqd-pro) `include` this Makefile and reuse the build
# pipeline without forking it; invoked directly in this checkout the
# two directories coincide and behavior is unchanged.
TOOLCHAIN_DIR := $(patsubst %/,%,$(dir $(lastword $(MAKEFILE_LIST))))

# ------------------------------------------------------------------------------
# Command helpers
# ------------------------------------------------------------------------------
D2VM := docker run --rm -i -v /var/run/docker.sock:/var/run/docker.sock --privileged -v $(PWD):/d2vm -w /d2vm ssst0n3/d2vm:v0.3.8-beta.0
LIBGUESTFS_IMAGE ?= ghcr.io/ssst0n3/libguestfs:latest

# ------------------------------------------------------------------------------
# Derived values
# ------------------------------------------------------------------------------
ENV_FILE = $(ENV)/.env

REPO = $(REGISTRY)/$(NAMESPACE)/$(IMAGE)
CTR = $(REPO):ctr_$(VERSION)
DQD_LATEST = $(REPO):latest
DQD_VERSION = $(REPO):$(VERSION)

# ------------------------------------------------------------------------------
# Validation and shared recipes
# ------------------------------------------------------------------------------
define require_env
$(if $(strip $(ENV)),,$(error ENV is required. Example: make $(1) ENV=ubuntu/22.04))
endef

define load_env
$(if $(wildcard $(ENV_FILE)),,$(error Missing env file: $(ENV_FILE)))
$(eval include $(ENV_FILE))
$(eval export $(shell sed -n 's/^\([A-Za-z_][A-Za-z0-9_]*\)=.*/\1/p' $(ENV_FILE)))
endef

# virt-sparsify copy mode zeroes the guest's free space through a qcow2
# overlay it creates in TMPDIR; the zero writes are not compacted, so the
# overlay transiently grows to ~the guest's free space (= ~SIZE). When /tmp
# is too small the appliance hits ENOSPC and dies with
# "virt-sparsify: error: exception: End_of_file" (observed on GitHub-hosted
# runners: "Max needed: 10.0G.  Free: 10.0G."). So point TMPDIR at the
# largest filesystem (script/sparsify_tmpdir.sh, mounted as the container's
# /tmp), and let virt-sparsify's own check fail loudly if even that is tight.
# Pick the temp dir BEFORE cd $(ENV): TOOLCHAIN_DIR is relative to the
# invocation directory and would not resolve after the cd.
define sparsify_qcow2
SPARSIFY_TMP=$$(bash $(TOOLCHAIN_DIR)/script/sparsify_tmpdir.sh $(SIZE)) && \
trap 'rm -rf "$$SPARSIFY_TMP"' EXIT && \
cd $(ENV) && \
docker run -i --rm -v $(PWD)/$(ENV):/data -v "$$SPARSIFY_TMP":/tmp -w /data --device=/dev/kvm $(LIBGUESTFS_IMAGE) virt-sparsify --check-tmpdir=fail --compress vm.qcow2 shrunk.qcow2 && \
mv -f shrunk.qcow2 vm.qcow2
endef

define docker_push_cmd
attempt=1; \
until docker push "$(1)"; do \
    if [ "$$attempt" -ge "$(PUSH_RETRIES)" ]; then \
        echo "docker push failed after $$attempt attempt(s): $(1)" >&2; \
        exit 1; \
    fi; \
    attempt=$$((attempt+1)); \
    echo "docker push failed; retrying $(1) in $(PUSH_RETRY_DELAY)s (attempt $$attempt/$(PUSH_RETRIES))" >&2; \
    sleep "$(PUSH_RETRY_DELAY)"; \
done
endef

define docker_push
@$(call docker_push_cmd,$(1))
endef

define time_begin
@if [ "$(TIME_STATS)" = "1" ]; then \
    time_file="/tmp/dqd-make-time-$@"; \
    start_time=$$(date +%s); \
    printf '%s\n' "$$start_time" > "$$time_file"; \
    echo "[TIME] $@ start"; \
fi
endef

define time_end
@if [ "$(TIME_STATS)" = "1" ]; then \
    time_file="/tmp/dqd-make-time-$@"; \
    if [ -f "$$time_file" ]; then \
        read -r start_time < "$$time_file"; \
    else \
        start_time=$$(date +%s); \
    fi; \
    end_time=$$(date +%s); \
    elapsed=$$((end_time-start_time)); \
    rm -f "$$time_file"; \
    echo "[TIME] $@ done in $${elapsed}s"; \
fi
endef

help:
	@printf '%s\n' \
	  'Usage: make <target> ENV=<path> [VM_PASSWORD=<password>] [SIZE=10G] [DEBUG=false] [TIME_STATS=1]' \
	  '' \
	  'Targets:' \
	  '  env    - validate ENV and load variables from $$(ENV)/.env' \
	  '  ci     - run CI target set from CI_MAKE_TARGETS (default: all)' \
	  '  ctr    - build container image (uses build.sh when present)' \
	  '  vm     - build VM artifact (v1: d2vm+sparsify vm.qcow2; v2: rootless bundle)' \
	  '  dqd    - package DQD image (v1: vm.qcow2; v2: deterministic multi-layer OCI)' \
	  '  smoke  - run pre-push smoke validation (KVM boot or offline manifest/OCI check)' \
	  '  push-ctr - push ctr tag only' \
	  '  push-dqd - push DQD versioned and latest tags (v2 uses cross-repo blob mount)' \
	  '  push   - push ctr and DQD tags' \
	  '  check-ssh-ports - verify SSH host ports are unique across environments' \
	  '  check-catalog - verify catalog.json matches the checkout' \
	  '  generate-catalog - regenerate catalog.json from the checkout' \
	  '  cli - build the Go dqd CLI into bin/dqd' \
	  '  generate_ssh_config - generate ssh_config/config and per-env ssh helpers' \
	  '  clean  - remove generated VM artifacts (vm.qcow2 and .v2-* dirs)' \
	  '  post-clean - run cleanup after build flow' \
	  '  all    - run clean, ctr, vm, dqd, smoke, push, post-clean, generate_ssh_config' \
	  '  dbg    - build debug DQD image' \
	  '' \
	  'Note: each target prints execution time as [TIME] ... (set TIME_STATS=0 to disable)' \
	  'Note: push targets retry with PUSH_RETRIES=3 and PUSH_RETRY_DELAY=10 by default'

env:
	$(call require_env,env)
	$(load_env)
	$(if $(strip $(IMAGE)),,$(error IMAGE is missing in $(ENV_FILE)))
	$(if $(strip $(VERSION)),,$(error VERSION is missing in $(ENV_FILE)))
	@:

ci: env
	$(time_begin)
	@TARGETS="$(if $(strip $(CI_MAKE_TARGETS)),$(CI_MAKE_TARGETS),all)"; \
	echo "Running CI targets '$$TARGETS' for ENV=$(ENV)"; \
	$(MAKE) $$TARGETS ENV=$(ENV)
	$(time_end)

check-ssh-ports:
	$(time_begin)
	bash $(TOOLCHAIN_DIR)/script/check_ssh_ports.sh "$(CURDIR)"
	bash $(TOOLCHAIN_DIR)/script/check_ssh_config_consistency.sh "$(CURDIR)"
	$(time_end)

# Catalog freshness: catalog.json AND the committed embedded snapshot
# (cli/internal/embedded/live) must be regenerated whenever
# environment files change. Enforced alongside the SSH port checks so
# CI catches stale catalogs.
check-catalog:
	$(time_begin)
	cd $(TOOLCHAIN_DIR)/cli && go run ./cmd/dqd-gen check --repo $(CURDIR)
	$(time_end)

# Regenerate both committed artifacts: catalog.json and the embedded
# config snapshot (so `go install` builds a current self-contained
# binary). Run this in every change that touches environment files.
# When included from a sibling checkout (TOOLCHAIN_DIR != CURDIR), only
# catalog.json is refreshed: the embedded snapshot belongs to this
# repository's CLI and must never embed another repository's (possibly private)
# environments.
generate-catalog:
	$(time_begin)
	cd $(TOOLCHAIN_DIR)/cli && go run ./cmd/dqd-gen catalog --repo $(CURDIR)
ifeq ($(abspath $(TOOLCHAIN_DIR)),$(abspath $(CURDIR)))
	cd $(TOOLCHAIN_DIR)/cli && go run ./cmd/dqd-gen embed --repo $(CURDIR) --out internal/embedded/live
else
	@echo "note: sibling checkout ($(CURDIR)) — refreshed catalog.json only; the embedded snapshot belongs to $(abspath $(TOOLCHAIN_DIR))"
endif
	$(time_end)

# Build the Go dqd CLI into bin/dqd. The embedded snapshot is
# committed, so a plain `go build`/`go install` works too; this
# target just refreshes it first so the binary matches this exact
# tree. (The legacy bash CLI lives in bin/dqd-sh, deprecated.)
# dqd-CLI-specific: refused when this Makefile is included from a
# sibling checkout (the embed step must never capture another's environments).
cli:
	$(time_begin)
ifeq ($(abspath $(TOOLCHAIN_DIR)),$(abspath $(CURDIR)))
	cd $(TOOLCHAIN_DIR)/cli && go run ./cmd/dqd-gen embed --repo $(CURDIR) --out internal/embedded/live
	cd $(TOOLCHAIN_DIR)/cli && go build -trimpath -ldflags "-X main.version=$$(git describe --tags --always --dirty 2>/dev/null || echo dev)" -o ../bin/dqd ./cmd/dqd
else
	$(error the cli target builds dqd's own CLI and embeds this checkout's environments; run it from $(abspath $(TOOLCHAIN_DIR)), not from a sibling checkout)
endif
	$(time_end)

generate_ssh_config: check-ssh-ports
	$(time_begin)
	bash $(TOOLCHAIN_DIR)/script/generate_ssh_config.sh "$(CURDIR)"
	$(time_end)

ctr: env
	$(time_begin)
	@echo "Building Docker image in directory $(ENV) with image name $(IMAGE) and version $(VERSION), TAG is $(CTR), SIZE is $(SIZE)"
	# Use if/else (not `A && B || C`): the latter silently falls through to
	# `docker build` when build.sh EXISTS but FAILS, masking the real error
	# (e.g. the legacy builder then reports "security.insecure is not allowed"
	# for a Dockerfile that needs buildx entitlements, hiding a no-space/disk
	# failure). Fall back to `docker build` only when build.sh is absent.
	@cd $(ENV) && { \
	    if [ -f build.sh ]; then \
	        DEBUG=$(DEBUG) ./build.sh $(CTR); \
	    elif [ "$(BUILDER)" = "v2" ]; then \
	        docker build --build-arg REGISTRY=$(REGISTRY) --build-arg NAMESPACE=$(NAMESPACE) -t $(CTR) .; \
	    else \
	        docker build -t $(CTR) .; \
	    fi ; \
	}
	$(time_end)

vm: env
	$(time_begin)
	@if [ "$(BUILDER)" = "v2" ]; then \
	    TOOLCHAIN_DIR="$(TOOLCHAIN_DIR)" REGISTRY="$(REGISTRY)" NAMESPACE="$(NAMESPACE)" \
	    DQD_V2_RUNTIME_NAMESPACE="$(DQD_V2_RUNTIME_NAMESPACE)" \
	    IMAGE="$(IMAGE)" VERSION="$(VERSION)" SIZE="$(SIZE)" V2_ARCH="$(V2_ARCH)" \
	    DQD_BUILDER_IMAGE="$(DQD_BUILDER_IMAGE)" DQD_V2_RUNTIME_IMAGE="$(DQD_V2_RUNTIME_IMAGE)" \
	    bash $(TOOLCHAIN_DIR)/script/v2_build.sh vm "$(ENV)"; \
	else \
	    $(D2VM) convert $(CTR) --kernel=$(KERNEL) $(if $(strip $(APPEND_TO_CMDLINE)),--append-to-cmdline="$(APPEND_TO_CMDLINE)") -s $(SIZE) -p $(VM_PASSWORD) -o $(ENV)/vm.qcow2 && \
	    $(sparsify_qcow2); \
	fi
	$(time_end)

dqd: env
	$(time_begin)
	@if [ "$(BUILDER)" = "v2" ]; then \
	    TOOLCHAIN_DIR="$(TOOLCHAIN_DIR)" REGISTRY="$(REGISTRY)" NAMESPACE="$(NAMESPACE)" \
	    DQD_V2_RUNTIME_NAMESPACE="$(DQD_V2_RUNTIME_NAMESPACE)" \
	    IMAGE="$(IMAGE)" VERSION="$(VERSION)" V2_ARCH="$(V2_ARCH)" V2_RUNTIME_ARCH="$(V2_RUNTIME_ARCH)" \
	    DQD_BUILDER_IMAGE="$(DQD_BUILDER_IMAGE)" DQD_V2_RUNTIME_IMAGE="$(DQD_V2_RUNTIME_IMAGE)" \
	    bash $(TOOLCHAIN_DIR)/script/v2_build.sh dqd "$(ENV)"; \
	else \
	    TMP_DIR=$$(mktemp -d -t dqd-build-XXXXXX) && \
	    trap 'rm -rf "$$TMP_DIR"' EXIT && \
	    cp -r $(TOOLCHAIN_DIR)/dqd/workspace/* "$$TMP_DIR" && \
	    cp $(ENV)/vm.qcow2 "$$TMP_DIR" && \
	    docker build -t $(DQD_VERSION) "$$TMP_DIR"; \
	fi
	$(time_end)

smoke: env
	$(time_begin)
	REPO_ROOT="$(CURDIR)" CI_SMOKE_ENABLE="$(CI_SMOKE_ENABLE)" CI_SMOKE_MODE="$(CI_SMOKE_MODE)" \
	bash $(TOOLCHAIN_DIR)/script/ci_smoke.sh "$(ENV)"
	$(time_end)

push-ctr: env
	$(time_begin)
	$(call docker_push,$(CTR))
	$(time_end)

push-dqd: env
	$(time_begin)
	@if [ "$(BUILDER)" = "v2" ]; then \
	    TOOLCHAIN_DIR="$(TOOLCHAIN_DIR)" REGISTRY="$(REGISTRY)" NAMESPACE="$(NAMESPACE)" \
	    DQD_V2_RUNTIME_NAMESPACE="$(DQD_V2_RUNTIME_NAMESPACE)" \
	    IMAGE="$(IMAGE)" VERSION="$(VERSION)" V2_ARCH="$(V2_ARCH)" V2_RUNTIME_ARCH="$(V2_RUNTIME_ARCH)" \
	    DQD_BUILDER_IMAGE="$(DQD_BUILDER_IMAGE)" DQD_V2_RUNTIME_IMAGE="$(DQD_V2_RUNTIME_IMAGE)" \
	    PUSH_RETRIES="$(PUSH_RETRIES)" PUSH_RETRY_DELAY="$(PUSH_RETRY_DELAY)" \
	    bash $(TOOLCHAIN_DIR)/script/v2_build.sh push-dqd "$(ENV)"; \
	else \
	    docker tag $(DQD_VERSION) $(DQD_LATEST) && \
	    { $(call docker_push_cmd,$(DQD_VERSION)); } && \
	    { $(call docker_push_cmd,$(DQD_LATEST)); }; \
	fi
	$(time_end)

push: push-ctr push-dqd

clean: env
	$(time_begin)
	$(call require_env,clean)
	rm -rf $(ENV)/vm.qcow2 $(ENV)/.v2-bundle $(ENV)/.v2-oci $(ENV)/.v2-oci-dbg $(ENV)/.v2-work
	$(time_end)

post-clean: clean
	$(time_begin)
	rm -f $(ENV)/1
	$(time_end)

all: env check-ssh-ports clean ctr vm dqd smoke push post-clean generate_ssh_config

dbg: clean ctr
	$(time_begin)
	$(D2VM) convert $(CTR) --append-to-cmdline nokaslr -p root -o $(ENV)/vm.qcow2
	$(sparsify_qcow2)
	cd $(ENV) && docker build -t $(DQD_VERSION) -f Dockerfile.dbg .
	$(time_end)

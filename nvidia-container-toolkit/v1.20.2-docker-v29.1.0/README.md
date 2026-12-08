# nvidia-container-toolkit v1.20.2 with docker v29.1.0

| Type | Image | Notes |
| ---- | ----- | ----- |
| dqd | ghcr.io/ctrsploit/nvidia-container-toolkit-v1.20.2-docker-v29.1.0:latest | points to `v0.1.0` |
| dqd | ghcr.io/ctrsploit/nvidia-container-toolkit-v1.20.2-docker-v29.1.0:v0.1.0 | fake-nvidia v0.9.1-beta.1 (adds NVML symbols required by jit-cdi/CDI per-device enumeration); nvidia-container-toolkit 1.20.2; docker 29.1.0 |
| ctr | ghcr.io/ctrsploit/nvidia-container-toolkit-v1.20.2-docker-v29.1.0:ctr_v0.1.0 | install real nvidia driver without kernel module; install i386 libs; fake-nvidia v0.9.1-beta.1; nvidia-container-toolkit 1.20.2; docker 29.1.0 |

## usage

### Start and connect

Recommended:

```shell
$ dqd up nvidia-container-toolkit/v1.20.2-docker-v29.1.0
$ ssh dqd-nvidia-container-toolkit-v1.20.2-docker-v29.1.0
```

Fallback without dqd CLI or SSH config:

```shell
$ cd nvidia-container-toolkit/v1.20.2-docker-v29.1.0
$ docker compose -f docker-compose.yml -f docker-compose.kvm.yml up -d
$ ./ssh
```

### Run a container with the NVIDIA runtime

```shell
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# docker run -tid --runtime=nvidia --gpus=all busybox
Unable to find image 'busybox:latest' locally
latest: Pulling from library/busybox
37bb94b0940b: Pulling fs layer
37bb94b0940b: Download complete
37bb94b0940b: Pull complete
46500c34ad0c: Download complete
Digest: sha256:a46257e06c82ad85242d0d38077d0a52d9896389ca60a1a59d3463db586e5fa4
Status: Downloaded newer image for busybox:latest
1b7cafcdc200b280d3d20248ad46e8e92030a71e24fd119d3d9baf755fa1e0fe
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# cat /run/containerd/io.containerd.runtime.v2.task/moby/1b7cafcdc200b280d3d20248ad46e8e92030a71e24fd119d3d9baf755fa1e0fe/config.json | jq .hooks
{
  "createRuntime": [
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-0-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-1-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-2-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-3-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    }
  ],
  "createContainer": [
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "create-symlinks",
        "--link",
        "../libnvidia-allocator.so.1::/usr/lib/x86_64-linux-gnu/gbm/nvidia-drm_gbm.so",
        "--link",
        "libglxserver_nvidia.so.575.57.08::/usr/lib64/xorg/modules/extensions/libglxserver_nvidia.so"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "create-symlinks",
        "--link",
        "libEGL_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libEGL_nvidia.so.0",
        "--link",
        "libGLESv1_CM_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLESv1_CM_nvidia.so.1",
        "--link",
        "libGLESv2_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLESv2_nvidia.so.2",
        "--link",
        "libGLX_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLX_indirect.so.0",
        "--link",
        "libGLX_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLX_nvidia.so.0",
        "--link",
        "libcuda.so.1::/usr/lib/x86_64-linux-gnu/libcuda.so",
        "--link",
        "libcuda.so.575.57.08::/usr/lib/x86_64-linux-gnu/libcuda.so.1",
        "--link",
        "libcudadebugger.so.575.57.08::/usr/lib/x86_64-linux-gnu/libcudadebugger.so.1",
        "--link",
        "libnvcuvid.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvcuvid.so.1",
        "--link",
        "libnvcuvid.so.1::/usr/lib/x86_64-linux-gnu/libnvcuvid.so",
        "--link",
        "libnvidia-allocator.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-allocator.so.1",
        "--link",
        "libnvidia-allocator.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-allocator.so",
        "--link",
        "libnvidia-cfg.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-cfg.so.1",
        "--link",
        "libnvidia-cfg.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-cfg.so",
        "--link",
        "libnvidia-encode.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-encode.so.1",
        "--link",
        "libnvidia-encode.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-encode.so",
        "--link",
        "libnvidia-fbc.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-fbc.so.1",
        "--link",
        "libnvidia-fbc.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-fbc.so",
        "--link",
        "libnvidia-ml.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-ml.so",
        "--link",
        "libnvidia-ngx.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-ngx.so.1",
        "--link",
        "libnvidia-nvvm.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-nvvm.so.4",
        "--link",
        "libnvidia-nvvm.so.4::/usr/lib/x86_64-linux-gnu/libnvidia-nvvm.so",
        "--link",
        "libnvidia-opencl.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-opencl.so.1",
        "--link",
        "libnvidia-opticalflow.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-opticalflow.so",
        "--link",
        "libnvidia-opticalflow.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-opticalflow.so.1",
        "--link",
        "libnvidia-ptxjitcompiler.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-ptxjitcompiler.so.1",
        "--link",
        "libnvidia-ptxjitcompiler.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-ptxjitcompiler.so",
        "--link",
        "libnvidia-sandboxutils.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so.1",
        "--link",
        "libnvidia-sandboxutils.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so",
        "--link",
        "libnvidia-vksc-core.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-vksc-core.so.1",
        "--link",
        "libnvoptix.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvoptix.so.1",
        "--link",
        "libvdpau_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/vdpau/libvdpau_nvidia.so.1"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "enable-cuda-compat",
        "--host-driver-version=575.57.08"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "update-ldcache",
        "--folder",
        "/usr/lib/x86_64-linux-gnu",
        "--folder",
        "/usr/lib/x86_64-linux-gnu/vdpau"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "disable-device-node-modification"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-ctk",
      "args": [
        "nvidia-ctk",
        "hook",
        "update-application-profile"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    }
  ]
}
```

On this docker version `--gpus=all` is served through the legacy device-injection path: the runtime injects `nvidia-ctk hook` entries, whereas fully qualified CDI device requests in the next section run the CDI spec's `nvidia-cdi-hook` entries.

### Generate and use CDI devices

At boot `nvidia-cdi-refresh.service` already generates `/var/run/cdi/nvidia.yaml`, so `docker run --device nvidia.com/gpu=all` works out of the box. The manual `nvidia-ctk cdi generate` below writes a second spec to `/etc/cdi/nvidia.yaml` and shows what generation walks through; `nvidia-ctk cdi list` merges both files.

```shell
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# nvidia-ctk cdi generate --output=/etc/cdi/nvidia.yaml
time="2026-12-08T06:20:04Z" level=info msg="Using /usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Using /usr/lib/x86_64-linux-gnu/libnvidia-ml.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Auto-detected mode as 'nvml'"
time="2026-12-08T06:20:04Z" level=warning msg="failed to shutdown NVML: Uninitialized"
time="2026-12-08T06:20:04Z" level=warning msg="failed to shutdown NVML: Uninitialized"
time="2026-12-08T06:20:04Z" level=info msg="Using driver version 575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /dev/nvidia-modeset as /dev/nvidia-modeset"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate /dev/nvidia-uvm-tools: /dev/nvidia-uvm-tools: not found"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate /dev/nvidia-uvm: /dev/nvidia-uvm: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /dev/nvidiactl as /dev/nvidiactl"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-egl-gbm.so.1.1.2 as /usr/lib/x86_64-linux-gnu/libnvidia-egl-gbm.so.1.1.2"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-egl-wayland.so.1.1.19 as /usr/lib/x86_64-linux-gnu/libnvidia-egl-wayland.so.1.1.19"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate libnvidia-egl-wayland2.so.*.*: libnvidia-egl-wayland2.so.*.*: not found\nlibnvidia-egl-wayland2.so.*.*: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-egl-xcb.so.1.0.2 as /usr/lib/x86_64-linux-gnu/libnvidia-egl-xcb.so.1.0.2"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-egl-xlib.so.1.0.2 as /usr/lib/x86_64-linux-gnu/libnvidia-egl-xlib.so.1.0.2"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-allocator.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-allocator.so.575.57.08"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate libnvidia-vulkan-producer.so.575.57.08: libnvidia-vulkan-producer.so.575.57.08: not found\nlibnvidia-vulkan-producer.so.575.57.08: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib64/xorg/modules/drivers/nvidia_drv.so as /usr/lib64/xorg/modules/drivers/nvidia_drv.so"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib64/xorg/modules/extensions/libglxserver_nvidia.so.575.57.08 as /usr/lib64/xorg/modules/extensions/libglxserver_nvidia.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/bin/nvidia-xconfig as /usr/bin/nvidia-xconfig"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/share/glvnd/egl_vendor.d/10_nvidia.json as /usr/share/glvnd/egl_vendor.d/10_nvidia.json"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/share/egl/egl_external_platform.d/15_nvidia_gbm.json as /usr/share/egl/egl_external_platform.d/15_nvidia_gbm.json"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/share/egl/egl_external_platform.d/10_nvidia_wayland.json as /usr/share/egl/egl_external_platform.d/10_nvidia_wayland.json"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate egl/egl_external_platform.d/09_nvidia_wayland2.json: egl/egl_external_platform.d/09_nvidia_wayland2.json: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/share/egl/egl_external_platform.d/20_nvidia_xcb.json as /usr/share/egl/egl_external_platform.d/20_nvidia_xcb.json"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/share/egl/egl_external_platform.d/20_nvidia_xlib.json as /usr/share/egl/egl_external_platform.d/20_nvidia_xlib.json"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/share/nvidia/nvoptix.bin as /usr/share/nvidia/nvoptix.bin"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate X11/xorg.conf.d/10-nvidia.conf: X11/xorg.conf.d/10-nvidia.conf: not found"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate X11/xorg.conf.d/nvidia-drm-outputclass.conf: X11/xorg.conf.d/nvidia-drm-outputclass.conf: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /etc/OpenCL/vendors/nvidia.icd as /etc/OpenCL/vendors/nvidia.icd"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /etc/vulkan/icd.d/nvidia_icd.json as /etc/vulkan/icd.d/nvidia_icd.json"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate vulkan/icd.d/nvidia_layers.json: vulkan/icd.d/nvidia_layers.json: not found\nvulkan/icd.d/nvidia_layers.json: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /etc/vulkan/implicit_layer.d/nvidia_layers.json as /etc/vulkan/implicit_layer.d/nvidia_layers.json"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate vulkan/icd.d/nvidia_icd.x86_64.json: vulkan/icd.d/nvidia_icd.x86_64.json: not found\nvulkan/icd.d/nvidia_icd.x86_64.json: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libEGL_nvidia.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libEGL_nvidia.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libGLESv1_CM_nvidia.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libGLESv1_CM_nvidia.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libGLESv2_nvidia.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libGLESv2_nvidia.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libGLX_nvidia.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libGLX_nvidia.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libcuda.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libcuda.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libcudadebugger.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libcudadebugger.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvcuvid.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvcuvid.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-allocator.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-allocator.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-cfg.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-cfg.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-eglcore.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-eglcore.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-encode.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-encode.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-fbc.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-fbc.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-glcore.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-glcore.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-glsi.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-glsi.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-glvkspirv.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-glvkspirv.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-gpucomp.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-gpucomp.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-gtk2.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-gtk2.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-gtk3.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-gtk3.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-ml.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-ml.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-ngx.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-ngx.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-nvvm.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-nvvm.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-opencl.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-opencl.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-opticalflow.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-opticalflow.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-pkcs11-openssl3.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-pkcs11-openssl3.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-pkcs11.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-pkcs11.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-present.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-present.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-ptxjitcompiler.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-ptxjitcompiler.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-rtcore.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-rtcore.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-tls.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-tls.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-vksc-core.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-vksc-core.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-wayland-client.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvidia-wayland-client.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvoptix.so.575.57.08 as /usr/lib/x86_64-linux-gnu/libnvoptix.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/vdpau/libvdpau_nvidia.so.575.57.08 as /usr/lib/x86_64-linux-gnu/vdpau/libvdpau_nvidia.so.575.57.08"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/lib/x86_64-linux-gnu/libnvidia-nvvm70.so.4 as /usr/lib/x86_64-linux-gnu/libnvidia-nvvm70.so.4"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate /nvidia-persistenced/socket: /nvidia-persistenced/socket: not found"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate /nvidia-fabricmanager/socket: /nvidia-fabricmanager/socket: not found"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate /tmp/nvidia-mps: /tmp/nvidia-mps: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /lib/firmware/nvidia/575.57.08/gsp_ga10x.bin as /lib/firmware/nvidia/575.57.08/gsp_ga10x.bin"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /lib/firmware/nvidia/575.57.08/gsp_tu10x.bin as /lib/firmware/nvidia/575.57.08/gsp_tu10x.bin"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate nvidia/575.57.08/ucodes*.bin: nvidia/575.57.08/ucodes*.bin: not found"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/bin/nvidia-smi as /usr/bin/nvidia-smi"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/bin/nvidia-debugdump as /usr/bin/nvidia-debugdump"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/bin/nvidia-persistenced as /usr/bin/nvidia-persistenced"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/bin/nvidia-cuda-mps-control as /usr/bin/nvidia-cuda-mps-control"
time="2026-12-08T06:20:04Z" level=info msg="Selecting /usr/bin/nvidia-cuda-mps-server as /usr/bin/nvidia-cuda-mps-server"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate nvidia-imex: nvidia-imex: not found"
time="2026-12-08T06:20:04Z" level=warning msg="Could not locate nvidia-imex-ctl: nvidia-imex-ctl: not found"
time="2026-12-08T06:20:04Z" level=info msg="Generated CDI spec with version 0.5.0"
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# nvidia-ctk cdi list
time="2026-12-08T06:20:04Z" level=info msg="Found 9 CDI devices"
nvidia.com/gpu=0
nvidia.com/gpu=1
nvidia.com/gpu=2
nvidia.com/gpu=3
nvidia.com/gpu=GPU-0-FAKE-UUID
nvidia.com/gpu=GPU-1-FAKE-UUID
nvidia.com/gpu=GPU-2-FAKE-UUID
nvidia.com/gpu=GPU-3-FAKE-UUID
nvidia.com/gpu=all
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# docker run -tid --runtime=nvidia -e NVIDIA_VISIBLE_DEVICES=nvidia.com/gpu=all busybox
1889587f799040c3a1f51ac4a88ccfe090263f59c15a0a82aeff35b7e2bc8b86
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# cat /run/containerd/io.containerd.runtime.v2.task/moby/1889587f799040c3a1f51ac4a88ccfe090263f59c15a0a82aeff35b7e2bc8b86/config.json | jq .hooks
{
  "createRuntime": [
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-0-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-1-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-2-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "apply-cuda-memory-limits",
        "--driver-root",
        "",
        "--gpu-id",
        "GPU-3-FAKE-UUID"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    }
  ],
  "createContainer": [
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "create-symlinks",
        "--link",
        "../libnvidia-allocator.so.1::/usr/lib/x86_64-linux-gnu/gbm/nvidia-drm_gbm.so",
        "--link",
        "libglxserver_nvidia.so.575.57.08::/usr/lib64/xorg/modules/extensions/libglxserver_nvidia.so"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "create-symlinks",
        "--link",
        "libEGL_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libEGL_nvidia.so.0",
        "--link",
        "libGLESv1_CM_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLESv1_CM_nvidia.so.1",
        "--link",
        "libGLESv2_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLESv2_nvidia.so.2",
        "--link",
        "libGLX_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLX_indirect.so.0",
        "--link",
        "libGLX_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/libGLX_nvidia.so.0",
        "--link",
        "libcuda.so.1::/usr/lib/x86_64-linux-gnu/libcuda.so",
        "--link",
        "libcuda.so.575.57.08::/usr/lib/x86_64-linux-gnu/libcuda.so.1",
        "--link",
        "libcudadebugger.so.575.57.08::/usr/lib/x86_64-linux-gnu/libcudadebugger.so.1",
        "--link",
        "libnvcuvid.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvcuvid.so.1",
        "--link",
        "libnvcuvid.so.1::/usr/lib/x86_64-linux-gnu/libnvcuvid.so",
        "--link",
        "libnvidia-allocator.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-allocator.so.1",
        "--link",
        "libnvidia-allocator.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-allocator.so",
        "--link",
        "libnvidia-cfg.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-cfg.so.1",
        "--link",
        "libnvidia-cfg.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-cfg.so",
        "--link",
        "libnvidia-encode.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-encode.so.1",
        "--link",
        "libnvidia-encode.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-encode.so",
        "--link",
        "libnvidia-fbc.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-fbc.so.1",
        "--link",
        "libnvidia-fbc.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-fbc.so",
        "--link",
        "libnvidia-ml.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-ml.so",
        "--link",
        "libnvidia-ngx.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-ngx.so.1",
        "--link",
        "libnvidia-nvvm.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-nvvm.so.4",
        "--link",
        "libnvidia-nvvm.so.4::/usr/lib/x86_64-linux-gnu/libnvidia-nvvm.so",
        "--link",
        "libnvidia-opencl.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-opencl.so.1",
        "--link",
        "libnvidia-opticalflow.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-opticalflow.so",
        "--link",
        "libnvidia-opticalflow.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-opticalflow.so.1",
        "--link",
        "libnvidia-ptxjitcompiler.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-ptxjitcompiler.so.1",
        "--link",
        "libnvidia-ptxjitcompiler.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-ptxjitcompiler.so",
        "--link",
        "libnvidia-sandboxutils.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so.1",
        "--link",
        "libnvidia-sandboxutils.so.1::/usr/lib/x86_64-linux-gnu/libnvidia-sandboxutils.so",
        "--link",
        "libnvidia-vksc-core.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvidia-vksc-core.so.1",
        "--link",
        "libnvoptix.so.575.57.08::/usr/lib/x86_64-linux-gnu/libnvoptix.so.1",
        "--link",
        "libvdpau_nvidia.so.575.57.08::/usr/lib/x86_64-linux-gnu/vdpau/libvdpau_nvidia.so.1"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "enable-cuda-compat",
        "--host-driver-version=575.57.08"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "update-ldcache",
        "--folder",
        "/usr/lib/x86_64-linux-gnu",
        "--folder",
        "/usr/lib/x86_64-linux-gnu/vdpau"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "disable-device-node-modification"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    },
    {
      "path": "/usr/bin/nvidia-cdi-hook",
      "args": [
        "nvidia-cdi-hook",
        "update-application-profile"
      ],
      "env": [
        "NVIDIA_CTK_DEBUG=false"
      ]
    }
  ]
}
```

```shell
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# docker run -tid --runtime=nvidia --device nvidia.com/gpu=all busybox
fc3a253b1c82d7fcf124a8d3cf4dde46f0b922d1a034abe3b7ef9e7d8c5cc52a
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# docker exec fc3a253b1c82 ls -l /dev/nvidia*
crw-rw-rw-    1 root     root      195, 254 Dec  8 06:20 /dev/nvidia-modeset
crw-rw-rw-    1 root     root      195,   0 Dec  8 06:20 /dev/nvidia0
crw-rw-rw-    1 root     root      195,   1 Dec  8 06:20 /dev/nvidia1
crw-rw-rw-    1 root     root      195,   2 Dec  8 06:20 /dev/nvidia2
crw-rw-rw-    1 root     root      195,   3 Dec  8 06:20 /dev/nvidia3
crw-rw-rw-    1 root     root      195, 255 Dec  8 06:20 /dev/nvidiactl
```

### Inspect the CDI auto-refresh mechanism

Since fake-nvidia v0.9.0-beta.1 the kernel module registers under the name `nvidia` (was `fake_nvidia_driver` in v0.1.0), so both identity checks of the auto-refresh mechanism match: the udev rule below fires on the module-add event at boot, and the `ExecCondition` grep finds `nvidia.ko` in `modules.dep`. `nvidia-cdi-refresh.service` therefore generates `/var/run/cdi/nvidia.yaml` automatically at boot — no manual `nvidia-ctk cdi generate` needed.

```shell
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# systemctl status nvidia-cdi-refresh.service
○ nvidia-cdi-refresh.service - Refresh NVIDIA CDI specification file
     Loaded: loaded (/usr/lib/systemd/system/nvidia-cdi-refresh.service; enabled; preset: enabled)
    Drop-In: /usr/lib/systemd/system/nvidia-cdi-refresh.service.d
             └─10-container-engines.conf
     Active: inactive (dead) since Tue 2026-12-08 06:19:21 UTC; 50s ago
TriggeredBy: ● nvidia-cdi-refresh.path
    Process: 429 ExecCondition=/bin/sh -c /usr/bin/grep -qE "/(nvidia|nvidia-current)[.]ko" /lib/modules/6.8.0-71-generic/modules.dep || [ -e /dev/dxg ] (code=exited, status=0/SUCCESS)
    Process: 434 ExecStart=/bin/sh -c /usr/bin/nvidia-smi -L || /usr/sbin/nvidia-smi -L || /usr/lib/wsl/lib/nvidia-smi -L (code=exited, status=0/SUCCESS)
    Process: 438 ExecStart=/bin/sh -c [ -e /dev/dxg ] || /usr/bin/grep -q "^nvgpu " /proc/modules || /usr/bin/nvidia-ctk system create-device-nodes --control-devices --load-kernel-modules || /usr/bin/nvidia-ctk system create-device-nodes --control-devices (code=exited, status=1/FAILURE)
    Process: 453 ExecStart=/usr/bin/nvidia-ctk cdi generate (code=exited, status=0/SUCCESS)
   Main PID: 453 (code=exited, status=0/SUCCESS)
        CPU: 139ms

Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=info msg="Selecting /usr/bin/nvidia-smi as /usr/bin/nvidia-smi"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=info msg="Selecting /usr/bin/nvidia-debugdump as /usr/bin/nvidia-debugdump"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=info msg="Selecting /usr/bin/nvidia-persistenced as /usr/bin/nvidia-persistenced"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=info msg="Selecting /usr/bin/nvidia-cuda-mps-control as /usr/bin/nvidia-cuda-mps-control"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=info msg="Selecting /usr/bin/nvidia-cuda-mps-server as /usr/bin/nvidia-cuda-mps-server"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=warning msg="Could not locate nvidia-imex: nvidia-imex: not found"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=warning msg="Could not locate nvidia-imex-ctl: nvidia-imex-ctl: not found"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 nvidia-ctk[453]: time="2026-12-08T06:19:21Z" level=info msg="Generated CDI spec with version 0.5.0"
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 systemd[1]: nvidia-cdi-refresh.service: Deactivated successfully.
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 systemd[1]: Finished nvidia-cdi-refresh.service - Refresh NVIDIA CDI specification file.
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# systemctl show -p ExecCondition nvidia-cdi-refresh.service
ExecCondition={ path=/bin/sh ; argv[]=/bin/sh -c /usr/bin/grep -qE "/(nvidia|nvidia-current)[.]ko" /lib/modules/6.8.0-71-generic/modules.dep || [ -e /dev/dxg ] ; ignore_errors=no ; start_time=[Tue 2026-12-08 06:19:21 UTC] ; stop_time=[Tue 2026-12-08 06:19:21 UTC] ; pid=429 ; code=exited ; status=0 }
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# grep -E "/(nvidia|nvidia-current)[.]ko" /lib/modules/$(uname -r)/modules.dep
kernel/drivers/extra/nvidia.ko:
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# modinfo nvidia
filename:       /lib/modules/6.8.0-71-generic/kernel/drivers/extra/nvidia.ko
description:    fake-nvidia: a fake NVIDIA driver registered under the name 'nvidia' for nvidia-container-toolkit / CDI-refresh compatibility research. NOT the proprietary NVIDIA driver.
version:        0.9.1-beta.1-fake
author:         ssst0n3 with gemini-2.5-pro, patched for multi-kernel by ChatGPT
license:        MIT
srcversion:     E51965D3FF5F0F9FADA17C5
depends:
retpoline:      Y
name:           nvidia
vermagic:       6.8.0-71-generic SMP preempt mod_unload modversions
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# systemctl show -p Environment nvidia-cdi-refresh.service
Environment=NVIDIA_CTK_CDI_OUTPUT_FILE_PATH=/var/run/cdi/nvidia.yaml
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# systemctl status nvidia-cdi-refresh.path
● nvidia-cdi-refresh.path - Trigger CDI refresh on NVIDIA driver or toolkit install / upgrade events
     Loaded: loaded (/usr/lib/systemd/system/nvidia-cdi-refresh.path; enabled; preset: enabled)
     Active: active (waiting) since Tue 2026-12-08 06:19:20 UTC; 51s ago
   Triggers: ● nvidia-cdi-refresh.service

Dec 08 06:19:20 nvidia-container-toolkit-1-20-2-docker-29-1-0 systemd[1]: Started nvidia-cdi-refresh.path - Trigger CDI refresh on NVIDIA driver or toolkit install / upgrade events.
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# grep ^ACTION /lib/udev/rules.d/99-nvidia-cdi-refresh.rules
ACTION=="add", SUBSYSTEM=="module", KERNEL=="nvidia|nvidia_current", TAG+="systemd", ENV{SYSTEMD_WANTS}+="nvidia-cdi-refresh.service"
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# ls /etc/cdi /var/run/cdi
/etc/cdi:
nvidia.yaml

/var/run/cdi:
nvidia.yaml
```

### Inspect fake NVIDIA devices

```shell
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# nvidia-container-cli info
NVRM version:   575.57.08
CUDA version:   12.2

Device Index:   0
Device Minor:   0
Model:          NVIDIA Tesla T4
Brand:          Tesla
GPU UUID:       GPU-0-FAKE-UUID
Bus Location:   00000000:00:00.0
Architecture:   7.5

Device Index:   1
Device Minor:   1
Model:          NVIDIA Tesla T4
Brand:          Tesla
GPU UUID:       GPU-1-FAKE-UUID
Bus Location:   00000000:00:00.0
Architecture:   7.5

Device Index:   2
Device Minor:   2
Model:          NVIDIA Tesla T4
Brand:          Tesla
GPU UUID:       GPU-2-FAKE-UUID
Bus Location:   00000000:00:00.0
Architecture:   7.5

Device Index:   3
Device Minor:   3
Model:          NVIDIA Tesla T4
Brand:          Tesla
GPU UUID:       GPU-3-FAKE-UUID
Bus Location:   00000000:00:00.0
Architecture:   7.5
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# lsmod | grep nvidia
nvidia                 12288  0
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# nvidia-smi -L
GPU 0: NVIDIA Tesla T4 (UUID: GPU-0-FAKE-UUID)
GPU 1: NVIDIA Tesla T4 (UUID: GPU-1-FAKE-UUID)
GPU 2: NVIDIA Tesla T4 (UUID: GPU-2-FAKE-UUID)
GPU 3: NVIDIA Tesla T4 (UUID: GPU-3-FAKE-UUID)
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# ls -lah /usr/lib/x86_64-linux-gnu/libnvidia-ml.so*
lrwxrwxrwx 1 root root  39 Dec  8 03:50 /usr/lib/x86_64-linux-gnu/libnvidia-ml.so -> /lib/x86_64-linux-gnu/libnvidia-ml.so.1
lrwxrwxrwx 1 root root  47 Dec  8 03:50 /usr/lib/x86_64-linux-gnu/libnvidia-ml.so.1 -> /lib/x86_64-linux-gnu/libnvidia-ml.so.575.57.08
-rwxr-xr-x 1 root root 35K Dec  8 03:50 /usr/lib/x86_64-linux-gnu/libnvidia-ml.so.575.57.08
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# systemctl status fake-nvidia-device
○ fake-nvidia-device.service - Create device nodes for fake nvidia driver
     Loaded: loaded (/etc/systemd/system/fake-nvidia-device.service; enabled; preset: enabled)
     Active: inactive (dead) since Tue 2026-12-08 06:19:21 UTC; 53s ago
    Process: 406 ExecStart=/usr/local/bin/fake-nvidia-device.sh (code=exited, status=0/SUCCESS)
   Main PID: 406 (code=exited, status=0/SUCCESS)
        CPU: 15ms

Dec 08 06:19:20 nvidia-container-toolkit-1-20-2-docker-29-1-0 systemd[1]: Starting fake-nvidia-device.service - Create device nodes for fake nvidia driver...
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 systemd[1]: fake-nvidia-device.service: Deactivated successfully.
Dec 08 06:19:21 nvidia-container-toolkit-1-20-2-docker-29-1-0 systemd[1]: Finished fake-nvidia-device.service - Create device nodes for fake nvidia driver.
```

### versions

```shell
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# nvidia-container-toolkit --version
NVIDIA Container Runtime Hook version 1.20.2
commit: adbd28c39b60f8eb7e03115b5ac61e58703f0ce7
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# docker --version
Docker version 29.1.0, build 360952c
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# containerd --version
containerd containerd.io v2.2.0 1c4457e00facac03ce1d75f7b6777a7a851e5c41
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# cat /etc/os-release
PRETTY_NAME="Ubuntu 24.04.4 LTS"
NAME="Ubuntu"
VERSION_ID="24.04"
VERSION="24.04.4 LTS (Noble Numbat)"
VERSION_CODENAME=noble
ID=ubuntu
ID_LIKE=debian
HOME_URL="https://www.ubuntu.com/"
SUPPORT_URL="https://help.ubuntu.com/"
BUG_REPORT_URL="https://bugs.launchpad.net/ubuntu/"
PRIVACY_POLICY_URL="https://www.ubuntu.com/legal/terms-and-policies/privacy-policy"
UBUNTU_CODENAME=noble
LOGO=ubuntu-logo
root@nvidia-container-toolkit-1-20-2-docker-29-1-0:~# uname -a
Linux nvidia-container-toolkit-1-20-2-docker-29-1-0 6.8.0-71-generic #71-Ubuntu SMP PREEMPT_DYNAMIC Tue Jul 22 16:52:38 UTC 2025 x86_64 x86_64 x86_64 GNU/Linux
```

## build

```shell
make all ENV=nvidia-container-toolkit/v1.20.2-docker-v29.1.0
```

for developers:

```dockerfile
FROM ghcr.io/ctrsploit/nvidia-container-toolkit-v1.20.2-docker-v29.1.0:ctr_v0.1.0
```

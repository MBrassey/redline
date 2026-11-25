# Making any hardware work

Paths below are relative to the root of this drive. Vendor files are in `hardware/`, searchable manuals are in `library/hardware/`, installer ISOs are in `os/`, and source code is in `src/` as `<owner>-<repo>.tar.gz`. Firmware versions are the newest published when this drive was built. Anything marked "verify" must be checked on the machine in front of you.

## Order of work for a salvaged machine

1. Safety and power first: confirm supply voltage and breaker size before plugging anything in.
2. Get airflow working. All fans present, lids on, baffles in place.
3. Boot SystemRescue from `os/`. It already has `ipmitool`, `smartmontools`, `nvme-cli`, `mdadm`, `hwinfo`, `dmidecode`, `pciutils`, `lm_sensors`, `flashrom`, `ddrescue`, `testdisk`, and `sg3_utils`.
4. Identify the hardware and read the BMC event log.
5. Test RAM with Memtest86+ and disks with `smartctl` before trusting either.
6. Copy any data you need before running anything that writes to a disk.
7. Install an OS, then the GPU and network drivers.

## Identify unknown hardware

Start with the machine's own records:

```sh
dmidecode -t system -t baseboard -t bios
dmidecode -t memory | grep -E 'Size|Part Number|Speed|Locator'
lscpu
lspci -nn
lspci -tv
lsusb
hwinfo --short
```

An unknown `lspci` line shows a `[vendor:device]` pair. Find the vendor at the start of a line in `hardware/ids/pci.ids` with `grep -n '^10de' hardware/ids/pci.ids`, then search for the device code in the indented lines below it. USB uses `hardware/ids/usb.ids`. Common vendor codes: `10de` NVIDIA, `1002` AMD, `8086` Intel, `15b3` Mellanox, `1000` Broadcom/LSI, `9005` Adaptec, `14e4` Broadcom network.

To see which driver claimed a device, and what is missing:

```sh
lspci -nnk
dmesg | grep -iE 'firmware|failed|error'
```

For a GPU's generation, search the device name in `hardware/nvidia/docs/supportedchips-*.html`. For a server with no OS, the BMC reports the model and parts: `ipmitool fru print` and `ipmitool sdr elist`.

## Boot anything

Boot-menu key is usually F11 on Dell, HPE, and Supermicro, and F12 on Lenovo. Verify on the POST screen.

If the drive will not boot:

- Turn off Secure Boot.
- Try both UEFI and Legacy/CSM. Very old servers may offer only Legacy.
- Try another USB port, including an internal one. Some servers are slow to enumerate USB, so watch for a longer POST.
- If the screen goes black after the bootloader, add `nomodeset` to the kernel line.
- If there is no monitor output at all, use the serial console. Add `console=ttyS0,115200n8` to the kernel line and connect with `ipmitool -I lanplus -H <bmc-ip> -U <user> -P <pass> sol activate`. The serial unit may be `ttyS1` on some boards; verify.

If disks do not show up in the installer:

- NVMe drives can be hidden behind Intel VMD or RST. Set the firmware storage mode to AHCI, or make sure the `vmd` module loads.
- Drives behind a RAID card appear only as virtual drives. See the RAID section.

If the machine powers on but never reaches POST:

1. Read the debug LEDs or front panel and look the code up in the server's manual.
2. Remove all add-in cards.
3. Fit one CPU in socket 1 and one DIMM in the slot the manual names as first.
4. Clear NVRAM with the jumper the manual shows. The R740 owner's manual, for example, lists `NVRAM_CLR` and `PWRD_EN` jumpers.
5. Add parts back one at a time.

Supermicro's POST code tables are not on this drive; see the last section.

## Installing from an ISO with no network

The ISOs double as small package repositories. Mount one and point apt at it:

```sh
mkdir -p /mnt/iso
mount -o loop os/ubuntu-24.04.5-live-server-amd64.iso /mnt/iso
echo 'deb [trusted=yes] file:/mnt/iso noble main restricted' > /etc/apt/sources.list.d/iso.list
apt-get update
```

Use `resolute` for Ubuntu 26.04 and `trixie main contrib non-free-firmware` for Debian 13.

What each ISO provides, checked against its published file list:

| ISO | Kernel | Compiler and headers | Prebuilt NVIDIA modules |
| --- | --- | --- | --- |
| Ubuntu 24.04.5 server | 6.8 and 7.0 | gcc, make, dkms, headers | 535-server, 580-server; 470-server for kernel 6.8.0-31 only |
| Ubuntu 26.04.1 server | 7.0 | No | 580-server, 595-server |
| Ubuntu 26.04.1 desktop | 7.0 | gcc, make, dkms, headers | 580, 595 |
| Debian 13 DVD-1 | 6.12 | gcc, make, headers | No; has `firmware-nvidia-graphics` |

For a machine with a GPU, Ubuntu 24.04.5 server is the best first choice, because it can install a driver with no compiling at all. The Debian DVD-1 list has no `dkms`, so on Debian run the NVIDIA installer without `--dkms`.

No Ubuntu ISO carries `ipmitool`, `smartmontools`, `lm-sensors`, or the kernel build tools `flex`, `bison`, and `libelf-dev`. For Ubuntu 24.04 only, these and their missing dependencies are in `hardware/linux/noble-tools/`. Install them together:

```sh
dpkg -i hardware/linux/noble-tools/*.deb
```

## NVIDIA: pick the driver branch

Data-center drivers are in `hardware/nvidia/datacenter/<version>/`, one per branch. Desktop drivers are in `hardware/nvidia/`. CUDA toolkits are in `hardware/nvidia/cuda/`.

| GPU generation | Examples | Use branch |
| --- | --- | --- |
| Blackwell | B200, B300, GB200, RTX PRO 6000 | 615 or 595 (570 is the minimum for HGX B200) |
| Hopper | H100, H200, H800 | 615, 595, or 580 (525 is the minimum for HGX H100) |
| Ada Lovelace | L40, L4, L2 | 615 or 595 |
| Ampere | A100, A40, A30, A10, A2 | 615, 595, or 580 |
| Turing | T4, RTX 20 series | 615, 595, or 580 |
| Volta, Pascal, Maxwell | V100, P100, P40, M60, GTX 900, GTX 1000 | 580 (listed in the 580 notes, absent from the 595 and 615 notes) |
| Kepler | K80, GTX 700 | 470 |
| Fermi and older | GTX 500 and earlier | No driver on this drive; use `nouveau` from the kernel |

Confirm the row in `hardware/nvidia/docs/release-notes-*.html`, or by searching the card in `supportedchips-*.html`.  `datacenter-driver-releases.json` lists every branch.

CUDA: 13.x dropped compilation for Maxwell, Pascal, and Volta, so use `cuda_12.9.1_575.57.08_linux.run` for those. Kepler needs an older CUDA that is not on this drive. Verify with the compatibility section of the CUDA release notes.

## NVIDIA: install the driver

Easiest path, on Ubuntu 24.04.5 from the ISO:

```sh
apt-get install nvidia-driver-580-server linux-modules-nvidia-580-server-generic
reboot
nvidia-smi
```

Run the ISO's real package names through `apt-cache search nvidia`, and match the module package to the running kernel with `uname -r`.

With the runfile, install prerequisites first. You need gcc, make, and headers for the running kernel:

```sh
apt-get install build-essential dkms linux-headers-$(uname -r)
printf 'blacklist nouveau\noptions nouveau modeset=0\n' > /etc/modprobe.d/blacklist-nouveau.conf
update-initramfs -u
reboot
systemctl isolate multi-user.target
sh hardware/nvidia/datacenter/580.196.07/NVIDIA-Linux-x86_64-580.196.07.run --dkms --no-opengl-files
nvidia-smi
```

Rules:

- Blackwell and later require the open kernel modules. Add `-m=kernel-open` on branches where it is not the default. On Turing through Hopper either works.
- From branch 615, package installs of the proprietary modules are no longer provided.
- Maxwell, Pascal, and Volta need the proprietary modules. The open modules do not support them.
- With Secure Boot on, the unsigned module will not load. Turn Secure Boot off.
- For Arm servers such as Grace, use `NVIDIA-Linux-aarch64-*.run` and `cuda_13.4.3_linux_sbsa.run`.

If `nvidia-smi` says it cannot communicate with the driver, check `dmesg | grep -iE 'nvrm|nvidia'`. Messages about BAR space usually mean Above 4G Decoding is off in firmware. Enable it, and if the board has it, Resizable BAR. Also check that `lsmod | grep nouveau` is empty.

## NVIDIA: NVLink, NVSwitch, and HGX

Eight-GPU HGX and DGX baseboards use NVSwitch and need Fabric Manager. Without it, CUDA can fail with `cudaErrorSystemNotReady` on A100-class systems. On H100 and later, NVLink trains in hardware, but the GPUs must still register with the fabric.

Fabric Manager must be the same version as the driver. The service checks this at startup and aborts on a mismatch. That is why each folder in `hardware/nvidia/datacenter/` holds a matching set:

```sh
cd hardware/nvidia/datacenter/580.196.07
dpkg -i libnvidia-nscq_*.deb libnvsdm_*.deb nvidia-fabricmanager_*.deb
systemctl enable --now nvidia-fabricmanager
systemctl status nvidia-fabricmanager
nvidia-smi -q | grep -i -A2 fabric
nvidia-smi nvlink --status
```

Branches 570 and older name packages with a branch suffix, such as `nvidia-fabricmanager-570`. Those came from NVIDIA's Ubuntu 22.04 repository; they should install on 24.04, but verify. Dependencies can differ, so read any `dpkg` errors.

HGX B200 and B100 also need the NVLink subnet manager and InfiniBand libraries:

```sh
dpkg -i hardware/nvidia/datacenter/nvlsm_*.deb
```

The Fabric Manager guide also requires an OFED driver plus `libibumad3` and `infiniband-diags`. Those are inside the MLNX_OFED bundle in `hardware/mellanox/`.

Check health with DCGM, from `hardware/nvidia/dcgm/`. Install `libdcgm`, `dcgmi`, and the `datacenter-gpu-manager-4-*` packages together, then:

```sh
systemctl enable --now nvidia-dcgm
dcgmi discovery -l
dcgmi diag -r 1
```

The longer diagnostic levels need the `cuda13` DCGM packages, and the higher levels stress the GPUs hard. Confirm cooling first. Read `library/hardware/nvidia/fabric-manager-user-guide.pdf` for partitions and troubleshooting. DGX guides are in the same folder, including the H100 service manual.

## AMD GPU bring-up

The `amdgpu` driver is in the Linux kernel. If it needs firmware, install `hardware/linux/linux-firmware-*.tar.xz`. For graphics and Redline's Vulkan runtime, nothing else is needed.

For compute with ROCm, `hardware/amd/rocm-installer-7.14.1-1.run` is a large self-contained installer. Run `sh hardware/amd/rocm-installer-7.14.1-1.run --help` for its options, and read the ROCm docs in `src/ROCm-ROCm.tar.gz`. Verify how it handles the driver on your OS. The `amdgpu-dkms` and `amdgpu-dkms-firmware` packages in `hardware/amd/` are built for Ubuntu 24.04 and give a newer driver than the kernel's when a card is too new.

```sh
dpkg -i hardware/amd/amdgpu-dkms-firmware_*.deb hardware/amd/amdgpu-dkms_*.deb
reboot
rocminfo
rocm-smi
```

ROCm officially supports Instinct and a limited list of Radeon cards. Check the support list in the ROCm docs for your exact card. Older cards can still run Vulkan work. EPYC tuning guides and Instinct data sheets are in `library/hardware/amd/`.

## Intel GPU and Gaudi bring-up

For Arc, Flex, and Max GPUs, the kernel `i915` or `xe` driver handles the card. Compute needs the user-space stack in `hardware/intel/`:

```sh
cd hardware/intel
dpkg -i libigdgmm12_*.deb intel-igc-core-2_*.deb intel-igc-opencl-2_*.deb \
  intel-opencl-icd_*.deb libze1_*.deb libze-intel-gpu1_*.deb intel-ocloc_*.deb
clinfo | head
```

`clinfo` is not guaranteed on the ISOs; verify. oneAPI runtime libraries, including SYCL, MKL, and the OpenCL CPU runtime, are in `hardware/intel/oneapi/`; install them together with `dpkg -i hardware/intel/oneapi/*.deb`. This drive has runtimes, not the full oneAPI compilers. Those are about the size of a large toolkit and were left out.

Gaudi packages for Ubuntu 24.04 are in `hardware/intel/gaudi/`, version 1.24.2: `habanalabs-dkms`, `habanalabs-firmware`, `habanalabs-firmware-tools`, `habanalabs-thunk`, `habanalabs-qual`, and `habanalabs-rdma-core`. The stack is `habanalabs-installer.sh` plus those packages, and the installer normally expects internet. Install with `dpkg -i` instead, then check with `hl-smi`. Gaudi cards need firmware that matches the driver. Verify on site with `hl-smi` and `dmesg`.

## BMC access and reset

The BMC is a small computer on the board. It runs whenever the server has wall power, even with the host off. Its dedicated network port is usually labeled. Vendor names: iDRAC (Dell), iLO (HPE), XCC (Lenovo), IPMI or BMC (Supermicro, most others).

Factory logins to try, on hardware you own or are responsible for:

| Vendor | User | Password |
| --- | --- | --- |
| Dell iDRAC | root | Pull-out tag or system badge; older units `calvin` |
| HPE iLO | Administrator | Serial label pull tab |
| Lenovo XCC | USERID | `PASSW0RD`, with a zero |
| Supermicro | ADMIN | Label on board or chassis; older boards `ADMIN` |

The surest reset works from the host OS over the local interface, with no BMC password needed. Boot SystemRescue, then:

```sh
modprobe ipmi_si
modprobe ipmi_devintf
ipmitool lan print 1
ipmitool user list 1
ipmitool user set password 2 'NewPass12345'
ipmitool user enable 2
ipmitool channel setaccess 1 2 link=on ipmi=on callin=on privilege=4
```

User ID 2 is common but not universal, so read `user list` first. To give the BMC an address:

```sh
ipmitool lan set 1 ipsrc static
ipmitool lan set 1 ipaddr 10.0.0.50
ipmitool lan set 1 netmask 255.255.255.0
```

If the BMC is hung or its web page is dead:

```sh
ipmitool mc reset cold
```

Wait a few minutes. If that fails, unplug all power for a minute or more so the BMC restarts. After that:

- HPE: iLO login can be bypassed with the System Maintenance Switch, also called the Security Override Switch. Find the position on the label inside the hood and in the guide, which notes that login authentication is not required while it is set. Set it back afterward.
- Dell: `racadm racresetcfg` resets iDRAC to defaults and needs racadm access. Defaults then come from the system badge.

Read `ipmitool sel elist` before clearing anything. It is often the record of why the machine was retired.

## Redfish

Newer BMCs speak Redfish, a JSON API over HTTPS. It works where IPMI has been disabled:

```sh
curl -k -u user:pass https://<bmc-ip>/redfish/v1/Systems
```

Tools are in `src/`: `DMTF-Redfishtool`, `dell-iDRAC-Redfish-Scripting`, and `HewlettPackard-python-ilorest-library`. HPE's `ilorest` binary is in `hardware/hpe/`. The standard is in `library/hardware/standards/`.

## Firmware

Do not flash unless something is broken or a part refuses to work. A power cut during a flash can kill a board. Use a UPS if you have one.

Dell is well covered, because these downloads need no login. `hardware/dell/` holds iDRAC firmware, BIOS, and diagnostics as `.EXE` update packages. Upload them through the iDRAC web page under firmware update. iDRAC accepts these Windows-format packages without Windows; the Remote Firmware Update feature may need a license, so verify on site.

| Files | Servers |
| --- | --- |
| `*2.40.40.40*` iDRAC8 | R630, R730, other 13th generation. Old version; a newer one exists but was not in the catalog |
| `*7.00.00.185*` iDRAC9 | R640, R740, other 14th generation |
| `*7.30.30.54*` iDRAC9 | R650, R750, R760, XE9680, XE8640 |
| `*1.30.60.52*` iDRAC10 | R670, R770, XE9780 |
| `BIOS_JJ09G` | R640, R740, R740xd, R940 |
| `BIOS_8VG5Y` | R650, R750, R750xa, T550 |
| `BIOS_YJRVF` | R660, R760, R760xa, XE9680, XE9640, XE8640 |

Dell's own release notes may require stepping through an intermediate version on very old firmware. `Catalog.xml.gz` lists each package and its hashes.

Other vendors' firmware is not on this drive, except that Linux `fwupd` can apply `.cab` files you already have. `flashrom` can read and write a BIOS chip directly. Always read a backup first with `flashrom -p internal -r backup.bin`, and read it twice to compare. Coreboot, UEFITool, and CHIPSEC source are in `src/` for deeper work. Reprogramming a soldered chip with an external programmer is the last resort.

Mellanox cards use `mlxup` in `hardware/mellanox/`, or `flint` from `mft`. `mlxup` online queries need internet, so verify what it can do offline. Vendor-branded cards have a specific PSID. Do not force firmware from another PSID.

## RAID and disk recovery

First rule: do not initialize, rebuild, or create anything until you have read the current state. Clone a failing disk before trying anything:

```sh
ddrescue -f -n /dev/sdX /mnt/spare/disk.img /mnt/spare/disk.map
ddrescue -f -r3 /dev/sdX /mnt/spare/disk.img /mnt/spare/disk.map
smartctl -a /dev/sdX
```

Linux software RAID:

```sh
cat /proc/mdstat
mdadm --examine /dev/sd[a-z]*
mdadm --assemble --scan --readonly
```

Compare the event counts in `--examine`. Use `--force` only after working out which disk went stale, and only on clones if the data matters.

ZFS: `zpool import` lists pools, then `zpool import -o readonly=on -f <pool>`. LVM: `pvscan`, `vgscan`, `vgchange -ay`.

Broadcom, LSI, MegaRAID, and most Dell PERC or Lenovo RAID cards work with `storcli` in `hardware/storage/`. Newer cards use `storcli2`. Install the deb, or unpack it with `dpkg -x`, then:

```sh
/opt/MegaRAID/storcli/storcli64 show
/opt/MegaRAID/storcli/storcli64 /c0 show all
/opt/MegaRAID/storcli/storcli64 /c0/eall/sall show
/opt/MegaRAID/storcli/storcli64 /c0/vall show
```

Drives moved from another machine show as foreign. Preview before importing:

```sh
/opt/MegaRAID/storcli/storcli64 /c0/fall show
/opt/MegaRAID/storcli/storcli64 /c0/fall import preview
/opt/MegaRAID/storcli/storcli64 /c0/fall import
```

Never run `/c0/fall delete` or create a new virtual drive on disks you want to keep. Security-locked drives need the original key. A dead RAID card's replacement should generally be the same family, with firmware at least as new. Manuals are in `library/hardware/storage/`.

HPE Smart Array uses `ssacli` in `hardware/hpe/`:

```sh
ssacli ctrl all show config
ssacli ctrl all show status
```

`testdisk` recovers partition tables, and `photorec` recovers files with no filesystem. Both write nothing to the source if you send output elsewhere.

## Power limits

Check before connecting. Continuous load should stay at 80 percent of a breaker's rating:

| Circuit | Usable continuous power |
| --- | --- |
| 120 V, 15 A | 1,440 W |
| 120 V, 20 A | 1,920 W |
| 240 V, 30 A | 5,760 W |

Published examples: DGX H100 is 10.2 kW maximum and DGX B200 is 14.3 kW maximum. Each uses six 3.3 kW supplies at 200 to 240 V AC. Neither can run on a home 120 V circuit. Check the server's label for the real figure, and read the rating on the supply itself.

Cap power to fit what you have. This also cuts heat:

```sh
nvidia-smi -pm 1
nvidia-smi -q -d POWER
nvidia-smi -pl 200
```

The first command shows the allowed range. The limit resets on reboot and on driver reload. On DGX B200 the manual documents a whole-system cap through `ipmitool raw 0x3c 0x81 0x05 <LSB> <MSB>`; for example, `0x70 0x17` is 6 kW. Use that only on that system and read the section first.

A multi-kilowatt GPU server will overwhelm most home solar setups. A smaller cap, or running one card in a workstation, is often the practical choice.

Connector warning: many data-center GPUs use an 8-pin CPU (EPS) power plug, not a PCIe plug, even though they look alike. Using the wrong cable can destroy the card or the supply. Check the card's documentation and measure if unsure.

## Cooling limits

Nearly all power becomes heat. 1 kW is about 3,400 BTU per hour, and one ton of air conditioning is 12,000 BTU per hour, or about 3.5 kW. A window unit cannot hold a loaded GPU server.

Published ambient limits: DGX H100 is 5 to 30 C, DGX B200 is 10 to 35 C. Check your own server's manual.

- Passive data-center GPUs have no fans. They depend on the server's airflow. In a desktop case they overheat quickly under load. Add a ducted blower, and verify temperature before running work.
- Keep all blanks, shrouds, and lids in place. Removing a lid reduces cooling in servers.
- Do not let hot exhaust return to the intake.
- Watch for at least the first hour of any heavy load.

```sh
nvidia-smi --query-gpu=temperature.gpu,power.draw,clocks_event_reasons.active --format=csv -l 5
sensors
ipmitool sdr type temperature
ipmitool sdr type fan
```

If `clocks_event_reasons.active` is not accepted by an older driver, use `nvidia-smi -q -d TEMPERATURE,PERFORMANCE`. Servers often run their fans at full speed if a part is missing or unrecognized. This can be normal with third-party cards.

## When a card needs a newer kernel

Symptoms: the device shows in `lspci` with no `Kernel driver in use`, or `dmesg` reports unknown hardware or missing firmware.

Try in this order:

1. Boot another ISO. Ubuntu 26.04.1 has kernel 7.0, SystemRescue is usually recent, and CachyOS tracks the newest kernels.
2. Add firmware. Unpack `hardware/linux/linux-firmware-*.tar.xz`, copy the missing file named in `dmesg` to `/lib/firmware/`, then rebuild the initramfs and reboot.
3. For AMD, use the `amdgpu-dkms` packages.
4. Build a kernel from source. The sources are `linux-7.3.1`, `6.18.60`, and `6.12.115` in `hardware/linux/`.

```sh
tar xf hardware/linux/linux-7.3.1.tar.xz -C /usr/src
cd /usr/src/linux-7.3.1
cp /boot/config-$(uname -r) .config
make olddefconfig
make -j$(nproc)
make modules_install
make install
```

This needs gcc, make, bc, flex, bison, and the OpenSSL and libelf headers. None of the ISOs has all of them, so use Ubuntu 24.04.5 server with `hardware/linux/noble-tools/`. That set was worked out from the ISO's file list but has not been test-installed; read any `dpkg` errors.

Watch out for the reverse problem: a kernel can be too new for an old driver. The NVIDIA 470 and 535 modules may not build on recent kernels. For those, use Ubuntu 24.04.5 with its prebuilt modules on kernel 6.8. The open NVIDIA module source in `src/NVIDIA-open-gpu-kernel-modules.tar.gz` can help if a build needs patching.

## Network and InfiniBand

Ethernet: `ip link`, `ethtool <dev>`. Most NICs are in the kernel. Missing firmware is the usual reason for a NIC that will not come up.

InfiniBand needs a subnet manager, or links will stay at `Initializing`. A managed switch may run one. Otherwise run `opensm` on exactly one host.

```sh
tar xzf hardware/mellanox/MLNX_OFED_LINUX-24.10-3.2.5.0-ubuntu24.04-x86_64.tgz -C /tmp
/tmp/MLNX_OFED_LINUX-*/mlnxofedinstall --without-fw-update
/etc/init.d/openibd restart
ibstat
ibstatus
ibv_devinfo
```

Verify which installer flags suit the host, and note that the OFED build must match the OS and kernel. Inbox drivers can be enough: `mlx5_core` and `mlx5_ib` are in the kernel, and `rdma-core` and `perftest` source are in `src/`.

To test speed, run `ib_write_bw` on one host, then `ib_write_bw <other-ip>` on another. ConnectX cards in VPI mode can switch between InfiniBand and Ethernet with `mlxconfig` from `mft`.

Switch guides on this drive: Juniper in `library/hardware/network/`, plus FRR and SONiC in `src/`. Cisco and Arista guides are not on this drive; see the last section. Transceiver and connector standards are in `library/hardware/standards/sff/`.

## Building a cluster from mixed nodes

Plan around what is actually different between nodes.

1. Record each node: CPU, RAM, GPU, network, and power with `dmidecode`, `lspci`, and `nvidia-smi -L`.
2. Put nodes with the same GPU type into one group. Mixed GPUs in a single job run at the speed of the slowest card, and many frameworks will not split one job across different memory sizes.
3. Use one OS and kernel everywhere. Keep the same CUDA major version in each group. PXE boot with iPXE from `src/` saves walking disks around.
4. Static IPs, a hosts file, and time sync. Slurm's authentication and distributed storage both break when clocks drift.
5. Separate networks if you can: management, storage, and compute.

Slurm in `src/` suits batch jobs. It tracks GPU types through GRES, so jobs can ask for a type: `--gres=gpu:a100:1`. Define each node's type in `slurm.conf` and `gres.conf`, and put them in different partitions. k3s in `src/k3s/` suits long-running services. vLLM serves one model across matching GPUs.

For a mix that cannot share one job, run a separate model server per group and put a router in front. Redline's router runs on one host and picks a model for that host; llama.cpp source in `src/` includes an RPC backend for splitting a model over the network. That is far slower than local memory, so test before relying on it.

Open MPI needs the same version on all nodes. Test with `ib_write_bw`, then a small MPI job, before running anything real. Check total power before adding each node.

## What this drive does not have

These exist but could not be fetched here. If you still have internet, get them by hand and put PDFs in `library/hardware/`, then run `redline index`.

Require a vendor account, entitlement, or contract:

- HPE firmware (Service Pack for ProLiant and iLO firmware) needs an entitlement. HPE tools and the iLO guide are here. The iLO and DL380 guides on this drive are Hitachi's OEM editions of the same products.
- DGX firmware and DGX OS ISOs come through NVIDIA Enterprise Support. Verify current rules. HGX baseboard firmware comes from the server maker.
- The PCI Express specifications need PCI-SIG membership.
- JEDEC memory standards need a free JEDEC account.

Free in a browser, but refused to the automatic downloader:

- Supermicro manuals, BMC guides, BIOS and BMC firmware, and POST code tables.
- Cisco configuration guides and the Arista EOS manual.
- Intel's IPMI 2.0 and FRU specifications. `ipmitool` and FreeIPMI source in `src/` show the same commands in code.

Not found as an open public PDF:

- Dell's XE9680 and R760 service manuals are web-only. Their technical guides are in `library/hardware/dell/`.
- Current iDRAC guides. The iDRAC9 guide and RACADM guide here are older editions, but most commands carry over.
- NVIDIA switch manuals are web pages, not PDFs.

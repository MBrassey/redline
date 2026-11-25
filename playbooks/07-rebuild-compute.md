# Rebuilding compute and networks

# Bringing up salvaged hardware

Boot SystemRescue or Ubuntu Server from this drive through Ventoy. `lspci -nn` identifies devices, and hardware/ids/pci.ids is the offline lookup. Install linux-firmware from hardware/linux. Run Memtest86+ and `smartctl -a` before trusting anything. A server without a working PSU, RAM, and airflow will fail: cool it first.

# Server management

IPMI: `ipmitool -I lanplus -H <bmc-ip> -U <user> -P <pass> chassis status`. Reset unknown BMC credentials locally with ipmitool from the host OS. Dell iDRAC, HPE iLO, and Supermicro IPMI all speak IPMI and usually Redfish. Vendor firmware and some manuals are behind support portals and are not on this drive. OpenBMC documentation is in src.

# GPUs

Run `redline hw`. For NVIDIA on Linux, install the driver from hardware/nvidia, newest branch that supports the card; old cards use the 470 or 550 branch. Tesla and data-center cards need good airflow, and some need a BIOS setting named Above 4G Decoding. NVLink and HGX systems, including Blackwell, need matching Fabric Manager; packages are in hardware/nvidia/datacenter and the version must match the driver exactly. AMD works through the stock amdgpu kernel driver and Redline's Vulkan runtime.

# Models scale with the machine

Once a GPU works, run Redline: the router detects it and selects the best model that fits. Add models by copying them to models/<id>. Large models in the catalog can be fetched while there is still internet. Splitting across cards uses tensor split automatically. vLLM source is in src for serving at scale.

# Cluster

For many nodes: k3s (air-gap images are in src/k3s) for services, or Slurm with Open MPI for batch jobs. Plan power first: a GPU server can draw several kilowatts, far beyond a home solar setup.

# Storage and file sharing

ZFS for data integrity on single hosts, Ceph or SeaweedFS across nodes, and Syncthing for simple replication. Keep a separate copy of everything important.

# Network from nothing

Start flat: one switch, static IP plan, one DNS server. WireGuard for encrypted links. OPNsense or Linux nftables for routing. RFCs define the protocols; Arch Wiki and Network Engineering Stack Exchange cover practice.

# Radio and LoRa

Meshtastic on ESP32 or nRF52 LoRa boards makes a text mesh with no license and no infrastructure. Antennas on height matter more than power. Reticulum extends a mesh over LoRa, packet radio, WiFi, and serial. US LoRa uses 915 MHz ISM band rules. Amateur radio transmissions normally require a license.

# Blockchain

If a ledger is truly needed, a small permissioned network with CometBFT is far cheaper than proof of work. Bitcoin and go-ethereum source are in src.

# Small aircraft and drones

ArduPilot and iNav source plus wiki docs are in src, and FAA handbooks are in library/aviation. Learning to fly from a book is very dangerous. Start with a simulator and small models. Small fixed-wing drones suit mapping and radio relay.

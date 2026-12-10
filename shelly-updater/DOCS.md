# Shelly Firmware Updater

Installs firmware on Gen2+ Shellys that have no internet access.

## How it works

1. The app finds Shellys with mDNS and with a subnet scan.
2. Once a day, or when you click **Check for firmware**, it reads
   `updates.shelly.cloud` and downloads the stable, beta and alternative
   firmware (for example Zigbee and Matter) for every device type it found.
   It sends one request per device type, not per device, with a pause
   between requests. A scan only asks for device types it has not seen
   before. Restarts do not cause a new check.
3. When you click Update, it uploads the ZIP to the device with
   `OTA.Start` / `OTA.Write`, the same way as the upload button in the
   Shelly web UI. The device installs it and reboots.

   Optional method "URL": the app calls `Shelly.Update` with
   `http://<home-assistant-ip>:8077/fw/<app>/<version>.zip` and the device
   downloads the file itself. This needs the firewall rule below.

## Setup

1. Open the app: **Settings → Apps → Shelly Firmware Updater → Open web UI**,
   or from the sidebar if **Show in sidebar** is on.
2. Under Settings, add the subnets of your Shellys, for example `192.168.1.0/24`.
3. Click **Scan for devices**.

Home Assistant must reach the Shellys on port 80. With the "URL" method,
the Shellys must also reach Home Assistant on TCP port **8077**.

## Switching Zigbee and Matter

Some Shellys have two firmwares. Use **Other firmware → Switch…**.
Pairings with the old ecosystem are lost. Pair the device again afterwards.

## Configuration tab

- **Site settings** (NTP server, Bluetooth) apply to every device. Devices
  that differ are marked. Nothing changes until you click **Apply**.
  Bluetooth: Gen2 switches the radio and Bluetooth control (RPC).
  Gen3/Gen4 can only switch Bluetooth control.
- **Per device:** name and mode (for example `cover` or `switch` on 2PM
  devices). These are read from the device and written to it directly.
- If a change needs a restart, the device shows "restart needed" and a
  **Restart** button. The app never restarts a device by itself.

## Old versions

Shelly only publishes the newest stable and beta firmware. Old versions
cannot be downloaded. The app deletes ZIPs that are no longer offered.

To free space, click **Delete cached firmware** under App settings. It
deletes all ZIPs. The next firmware check downloads the offered versions
again. This is not possible while a firmware check or an update runs.

## Limits

- Gen2 and newer only. Gen1 is not supported.
- Devices with a password (auth) are not supported yet.

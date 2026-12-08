# Changelog

## 0.1.3

- Home Assistant now downloads a pre-built image from GitHub instead of
  building the add-on on your machine. Installs and updates are much faster.

## 0.1.2

- Fewer requests to the Shelly update server: a full check runs once a day
  (was every 6 hours) or when you click **Check for firmware**. A scan only
  fetches the index of new device types. Zigbee and Matter variants of a
  device share one request. A pause of 2 s separates the requests.
- The firmware index is stored in `/data`, so a restart does not fetch it again.
- A failed check is retried after 1 hour.
- Gentler subnet scan: 16 parallel probes (was 64).
- Updated the Alpine base image to 3.25 and the GitHub Actions to their latest versions.

## 0.1.1

- New: **Delete cached firmware** button under Add-on settings, with the cache size.
- Fix: on a fresh install with no devices, the UI showed
  "Cannot reach the add-on: Cannot read properties of null".

## 0.1.0

First release.

- Finds Gen2+ Shellys with mDNS and a subnet scan.
- Caches stable, beta and alternative firmware from `updates.shelly.cloud` every 6 hours.
- Updates devices one by one or in bulk, by upload (`OTA.Start` / `OTA.Write`) or by URL (`Shelly.Update`).
- Switches between Zigbee and Matter firmware.
- Site settings (NTP server, Bluetooth) and per-device name and mode.

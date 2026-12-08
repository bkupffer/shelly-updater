# Changelog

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

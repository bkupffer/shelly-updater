# Shelly Firmware Updater – Home Assistant add-on

Installs firmware on Gen2+ Shelly devices that have **no internet access**.

The add-on downloads the firmware from Shelly's update server. Then it
uploads the firmware to your Shellys in the local network.

> **This add-on is fully vibe coded.**
> All code, tests and docs were written by an AI (Claude). A human gave the
> direction and tested it on real devices. There was no classic code review.
> Use it at your own risk. Flashing firmware can brick a device.

![Shelly Updater: device list with installed, stable and beta firmware](docs/screenshot.png)

## Features

- Finds Shellys with mDNS and a subnet scan.
- Checks `updates.shelly.cloud` once a day or on click, one request per
  device type. Caches stable, beta and alternative firmware
  (for example Zigbee ↔ Matter).
- Updates devices one by one or in bulk. Manual only, never automatic.
- Upload like the Shelly web UI (`OTA.Start` / `OTA.Write`), or let the
  device download the file from the add-on (`Shelly.Update`).
- Switch between Zigbee and Matter firmware.
- Site settings (NTP server, Bluetooth) for all devices. Name and mode per device.

## Installation

1. In Home Assistant, open **Settings → Add-ons → Add-on Store**.
2. Open the menu (⋮) → **Repositories**.
3. Add `https://github.com/bkupffer/shelly-updater`.
4. Install **Shelly Firmware Updater** and start it.
5. Open it from the sidebar. Add your subnets under Settings and click **Scan for devices**.

Full user docs: [shelly-updater/DOCS.md](shelly-updater/DOCS.md).

## Limits

- Gen2 and newer only. Gen1 is not supported.
- Devices with a password (auth) are not supported yet.
- Shelly only publishes the newest stable and beta. Old versions cannot be
  downloaded. Only ZIPs cached earlier can be installed again.

## Development

Needs Go (see `shelly-updater/go.mod`) and `make`.

```sh
make test   # go vet + tests with race detector
make dev    # build and run locally, UI at http://localhost:8077/
make docker # build the add-on image
```

## Contributing

Pull requests are welcome. See [CONTRIBUTING.md](CONTRIBUTING.md).

## Disclaimer

Not affiliated with Shelly / Allterco Robotics. "Shelly" is a trademark of
its owner.

## License

[MIT](LICENSE)

# Contributing

Everyone is welcome to open a pull request. Bug reports and ideas are welcome too.

## Pull requests

1. Fork the repo and create a branch from `main`.
2. Make your change. Keep one topic per pull request.
3. Run `make test`. It must pass.
4. If users will notice the change, add a line to
   [shelly-updater/CHANGELOG.md](shelly-updater/CHANGELOG.md).
5. Open the pull request and describe what you changed and why.

AI-written code is fine. This project is fully vibe coded itself.
Please test your change, ideally on a real device, and say in the pull
request which devices you tested.

## Bug reports

Open an issue and include:

- the add-on version,
- the device model and firmware version (from `GET http://<device>/shelly`),
- what you expected and what happened,
- the add-on log.

Remove IP addresses, device names and other personal data from logs first.

## Security problems

Do not open a public issue. See [SECURITY.md](SECURITY.md).

## License

By contributing, you agree that your code is released under the
[MIT License](LICENSE).

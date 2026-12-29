# bambu-mcp

An [MCP](https://modelcontextprotocol.io) server for Bambu Lab 3D printers. An AI assistant can read a printer's state, look through its camera, slice models with Bambu Studio and, when you allow it, control the printer and start prints. It works on the local network, without a Bambu cloud account.

> [!IMPORTANT]
> Unofficial, not affiliated with Bambu Lab. Only a P2S on macOS has been tried. Stay near the printer the first time you use control or printing.

## Install

You need Go 1.26, [Bambu Studio](https://bambulab.com/en/download/studio) for slicing, and ffmpeg for the camera of every model but the A1, A1 mini, A2L, P1P and P1S.

```bash
go install github.com/sivchari/bambu-mcp/cmd/bambu-mcp@latest
bambu-mcp setup   # finds the printer and asks for its access code
bambu-mcp check   # says what works
claude mcp add bambu --scope user -- bambu-mcp
```

Other clients take `{"command": "bambu-mcp", "args": []}`.

The access code is on the printer's screen, with the LAN settings. It is kept in the operating system's keychain. Do not type it into a chat.

## Switches

Without a switch no tool changes a printer or replaces a file. Switches go after the command, as in `bambu-mcp --allow-control`.

- `--allow-control` lets the assistant steer the printer: pause and stop, heat, change filament, calibrate, change settings and delete files.
- `--allow-print` lets it upload files and start prints, and includes `--allow-control`.
- `--require-dialog` refuses to take a confirmation from a client without dialogs.
- `--allow-untried` lets `start_print` use the nozzle rack of an H2C, H3C or P3C and the AMS lite of an A2L. Like everything but the P2S, nobody has tried these, and here a mistake can start a print in mid-air.

`bambu-mcp help serve` lists the other flags.

- **Control and printing need Developer Mode** on the printer. While it is on, the printer is off Bambu's cloud, so the Handy app does not reach it.
- **You confirm** whatever starts or stops a print, heats or moves the printer, or deletes or replaces a file on it. A client without dialogs gets a one-time token instead, and the assistant is told to ask you first.
- **The server cannot see whether the build plate is empty.** Look before you confirm a print.

## License

[MIT](LICENSE)

package cli

// usageText returns the help of a command, the overview for an empty name and
// nothing for an unknown one.
func usageText(command string) string {
	switch command {
	case "":
		return `bambu-mcp is an MCP server for Bambu Lab printers.

Usage: bambu-mcp [command] [flags]

Commands:
  serve            run the MCP server on stdin and stdout (the default)
  setup            find a printer and save it with its access code
  printers         list the configured printers
  remove <name>    remove a printer and its access code
  check            report what works and what does not, without changing anything
  update-errors    download Bambu's error texts for the configured printers
  version          print the version
  help [command]   show the flags of a command
`
	case "update-errors":
		return `Usage: bambu-mcp update-errors [flags]

Downloads the texts and recovery actions of printer errors from e.bambulab.com,
as Bambu Studio does, for the series of the configured printers. Only the series
(the first three characters of a serial number) and the language are sent. It
saves them in this program's cache folder and never runs by itself.

Flags:
  --language <code>  language of the texts (default en)
  --config <file>    printers file
`
	case "serve":
		return `Usage: bambu-mcp [serve] [flags]

Runs the MCP server on stdin and stdout. Without switches no tool changes a
printer or replaces a file.

Flags:
  --allow-control    allow controlling the printers
  --allow-print      allow starting prints; includes --allow-control
  --require-dialog   with --allow-control, require a confirmation dialog
  --allow-untried    with --allow-print, start the riskiest of untried prints:
                     with a nozzle rack and from the AMS lite of an A2L
  --config <file>    printers file (BAMBU_MCP_CONFIG)
  --studio <path>    where Bambu Studio is
  --ffmpeg <path>    ffmpeg program, for RTSP cameras

BAMBU_MCP_ACCESS_CODE_<NAME> gives the access code of the printer <name> and
goes before the keychain.
`
	case "setup":
		return `Usage: bambu-mcp setup [flags]

Listens for printers on the LAN, asks for what is missing, tests the connection
without changing anything on the printer, then saves the printer to the printers
file and its access code to the keychain. Without a keychain it saves the
printer and says which environment variable to set.

When the test fails, setup asks on a terminal whether to save anyway. With --yes
or --stdin-code it saves nothing and exits with 1.

The access code is typed at a hidden prompt, or piped in with --stdin-code. It
is never a flag or an argument.

Flags:
  --name <name>      name to call the printer
  --host <address>   IP address or host name
  --serial <serial>  serial number
  --model <model>    model, such as P2S; derived from the serial number if empty
  --stdin-code       read the access code from a pipe; needs --name, --host, --serial
  --yes              replace an entry for the same serial number without asking
  --listen <time>    how long to listen for printers (default 10s)
  --config <file>    printers file (BAMBU_MCP_CONFIG)

Example: <command that prints the code> | bambu-mcp setup --stdin-code --name desk --host <address> --serial <serial>
`
	case "printers":
		return `Usage: bambu-mcp printers [--config <file>]

Lists the configured printers.
`
	case "remove":
		return `Usage: bambu-mcp remove <name> [--yes] [--config <file>]

Removes a printer from the printers file and its access code from the keychain,
after confirmation.
`
	case "check":
		return `Usage: bambu-mcp check [--json] [flags]

Reports for every printer whether it is reachable, its certificate, access code,
model, firmware, Developer Mode and camera, then Bambu Studio and ffmpeg. It only
reads. It exits with 1 when there is a problem.

Flags: --json, --config, --studio and --ffmpeg.
`
	case "version":
		return "Usage: bambu-mcp version\n"
	case "help":
		return "Usage: bambu-mcp help [command]\n"
	default:
		return ""
	}
}

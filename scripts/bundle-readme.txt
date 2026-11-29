ProctorNode @VERSION@
====================

Monitoring, lock screens, file delivery and exam proctoring for the computers on
your own network. Nothing leaves your LAN.

Start the console (on the proctor's PC)
---------------------------------------
Easiest: double-click ProctorNode (ProctorNode.app on macOS, ProctorNode.exe on
Windows). The console opens in its own window: no terminal and no certificate
warning. On first start it shows the one-time "admin" password. Closing the
window stops the console. Its data lives in .proctornode in your home folder.
(Windows needs WebView2, already part of Windows
10/11; Linux needs libwebkit2gtk-4.1. macOS: the first time, right-click the
app -> Open, because it is unsigned.)

Or run it from a terminal:
  Windows:      double-click proctornode-console@EXT@, or run it from a terminal
  Linux/macOS:  ./proctornode-console

Then open https://localhost:8443 in a browser. The console uses its own
self-signed certificate, so the browser warns once; continue to the page.
On first start the console prints a one-time password for the "admin" account.

  macOS: if the system says the app can't be opened, run once:
    xattr -d com.apple.quarantine proctornode-console

Add client computers
--------------------
Sign in, open Settings -> Add devices, and paste the one-line command shown
there on each Windows or Linux client. The agent builds in this folder are what
the console serves to clients, so keep them next to proctornode-console.
For Chromebooks, use the Chromebook setup link on the same page.

New devices appear as pending; approve them in the console.

Files
-----
  ProctorNode(.app|.exe)           the console as a desktop app (if built for this OS)
  proctornode-console@EXT@            the console (web UI + server)
  proctornode-agent-<os>-<arch>    client agents, served by the console
                                   (windows7-*: for Windows 7 SP1 and 8.1 clients)
  proctornode-chromeos-agent.zip   the Chromebook extension
  SHA256SUMS                       checksums of the files above

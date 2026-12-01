# runtime/ — files bundled next to the executables

Place these files here before running `build.bat` (or let the script warn):

- WinDivert.dll / WinDivert64.sys — https://github.com/basil00/Divert/releases
  (needed for sing-box TUN mode). `build.bat` fetches both from the pinned
  2.2.2 archive and verifies their SHA-256 before Step 1; copies that are
  already present with the expected hashes are kept.

Anything present here is copied to `gui/build/bin` and staged into the
portable ZIP / installer automatically.

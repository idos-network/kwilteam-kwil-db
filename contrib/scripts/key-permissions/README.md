# Check earlier CLI key exports

Use this optional tool on Linux or macOS to check known files created by
`kwil-cli utils generate-key --out`. A CLI upgrade only protects new exports.
A file with mode 0644 remains readable under the old permissions until its
owner restricts them.

## Inventory before repair

1. List known exports from provisioning records, including earlier destinations,
   copies and backups. Record the expected number of distinct paths per host,
   the owner and any locations outside your control. Stop concurrent writes
   and run as the file owner from a trusted directory. Use absolute paths in
   trusted directories with no symlink components. Avoid wildcards.
2. Build the tool from the repository root and check the explicit list. The
   example variables stand for paths. Never pass key contents.

   ```sh
   go build -o ./key-permissions ./contrib/scripts/key-permissions
   ./key-permissions -- "$first_export" "$second_export"
   ```

3. Compare the number of entries with the inventory. Each argument counts once,
   including duplicates. The check reports positions and totals only. It never
   reads the key bytes. File paths in command arguments may be visible locally.
   An empty list, group or other access, and unresolved entries give a nonzero
   exit status. Missing paths, foreign owners, nonregular files, final symlinks
   and multiply linked files need individual review. The tool also refuses
   executable files and files with setuid, setgid or sticky bits.

## Repair and verify

After verifying the list, use the same paths for both commands.

```sh
./key-permissions --repair -- "$first_export" "$second_export"
./key-permissions -- "$first_export" "$second_export"
```

Repair checks identity and ownership on the open file before restricting the
mode. It preserves owner read and write bits without granting any new access.
For example, 0644 becomes 0600 and 0440 becomes 0400. A failed operation
leaves the entry unresolved. Earlier successful changes are retained. Rerunning
the same list is safe. For a known regular file owned by you, the manual
alternative for mode 0644 is `chmod 600` followed by a fresh check.

Record the date, host coverage, owner, expected count, before and after counts,
unresolved entries and rotation status in the private operator record. Check ACLs
and copies separately. Replacing permissions cannot undo past access. Rotate any
potentially exposed keys and retire the old ones through the normal owner process.

A clean result covers only the supplied paths and their Unix mode bits. Missing
inventory, unverified copies or unresolved exposures must stay open. If no keys
were exported, document how that was established for every applicable host.

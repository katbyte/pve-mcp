# Connecting to a PVE

How the address, the certificate, the token and root's password are used. The settings themselves are in the [README](../README.md#settings).

## The address

Any node of a cluster answers for all of it. `pve1.example.net` is taken as `https://pve1.example.net:8006`. An `http://` address is refused: PVE serves its API on https alone, and a token sent over http can be read on the way.

## The certificate

A node comes with a certificate PVE made itself. Nothing trusts it unasked.

**Give the node's fingerprint.** It is on the node's page under System, Certificates, as `AB:CD:...`. Pass it with `--fingerprint` (`PVE_FINGERPRINT`). The node is then known by that certificate alone, whatever name is on it. A new certificate needs the new fingerprint.

**Or give the node a proper certificate.** One made out to the name it is reached by needs nothing, or `--ca-file` (`PVE_CA_FILE`) for an authority of your own.

**Or switch the check off.** `--skip-certificate-check` takes whatever certificate is shown, so nothing proves it is your node that answers.

## The token

Make one under Datacenter, Permissions, API Tokens. PVE shows it once, as `user@realm!name=secret`, and that whole text is the token. Pass it with `--token` (`PVE_TOKEN`), or in a file with `--token-file`.

A token with privilege separation may do only what it is given itself, and never more than its user. One without has all its user's rights.

- **To read:** the `PVEAuditor` role on `/`.
- **To start and stop guests:** `VM.PowerMgmt` on them.
- **To take and remove snapshots:** `VM.Snapshot` on the guests. Going back takes it or `VM.Snapshot.Rollback`.
- **To back up:** `VM.Backup` on the guests, and `Datastore.AllocateSpace` on the storage.
- **To stop a task another user started:** `Sys.Modify` on its node.
- **To move guests:** `VM.Migrate` on them.
- **To add or take out a storage:** `Datastore.Allocate` on `/storage`.
- **To change a node, its network or its disks:** `Sys.Modify` on it, and `Sys.PowerMgmt` to reboot, shut down or wake it.
- **For the rest:** the `Administrator` role on `/` covers every tool. When a right is missing, PVE's refusal names it and where.

`server_info` says what the token may do, and what it cannot see.

## Root's password

PVE lets only root@pam, signed in with its password, make a cluster, add a node to one or remove one. It takes no API token for these, not even root's own. Put the password in a file only you can read and pass it with `--root-password-file` (`PVE_ROOT_PASSWORD_FILE`). Without it those three tools refuse, and the rest work as before.

A node being added is signed in to with the same password, so it must have the same root password as the cluster. The password is never answered or logged.

## Logging

`--log` (`PVE_LOG`, or `LOG` in the settings file) sets how much is logged: `info`, `debug`, or `trace` for every request, with the token hidden. Warnings and errors alone unless given.

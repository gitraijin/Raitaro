# Signing keys

`test-secureboot.key` / `test-secureboot.crt` are a **test key pair**:
self-signed, RSA-2048/SHA-256, valid until 2036, private key in git on
purpose (nothing in it is secret). They sign the unified kernel images and
the boot loader of every build, so Secure Boot can be tested end to end.

A real build signs with the release keys instead. Point the build at them
with two environment variables; nothing else changes:

    RAITARO_SIGN_KEY=/path/to/release.key \
    RAITARO_SIGN_CERT=/path/to/release.crt \
    ./build.sh

The release keys never leave the build machine and are not in git. The test certificate is enrolled on a machine by
systemd-boot itself (the image carries it in `/loader/keys/auto`, see
`SecureBootAutoEnroll` in `mkosi.conf`), so a machine built with the test
key boots with Secure Boot on and nothing has to be enrolled by hand.
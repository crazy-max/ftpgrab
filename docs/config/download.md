# Download configuration

!!! example
    ```yaml
    download:
      output: /download
      uid: 1000
      gid: 1000
      chmodFile: 0o644
      chmodDir: 0o755
      include:
        - ^Mr\.Robot\.S04.+(VOSTFR|SUBFRENCH).+(720p).+(HDTV|WEB-DL|WEBRip).+
      exclude:
        - \.nfo$
      since: 2019-02-01T18:50:05Z
      retry: 3
      concurrency: 1
      force: false
      hideSkipped: false
      tempFirst: false
      createBaseDir: false
    ```

## `output`

Output destination folder of downloaded files. Env var
`FTPGRAB_DOWNLOAD_OUTPUT` overrides this value.

Downloads stay within this directory. Symlinks with absolute targets or
relative targets outside it cannot be followed.

!!! example "Config file"
    ```yaml
    download:
      output: /download
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_OUTPUT`

## `uid`

Owner user applied to downloaded files. (default to caller)

!!! example "Config file"
    ```yaml
    download:
      uid: 1000
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_UID`

## `gid`

Owner group applied to downloaded files. (default to caller)

!!! example "Config file"
    ```yaml
    download:
      gid: 1000
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_GID`

## `chmodFile`

Permissions applied to files. (default: `0o644`)

!!! example "Config file"
    ```yaml
    download:
      chmodFile: 0o644
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_CHMODFILE`

## `chmodDir`

Permissions applied to folders. (default: `0o755`)

!!! example "Config file"
    ```yaml
    download:
      chmodDir: 0o755
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_CHMODDIR`

## `include`

List of regular expressions to include files.

!!! example "Config file"
    ```yaml
    download:
      include:
        - ^Mr\.Robot\.S04.+(VOSTFR|SUBFRENCH).+(720p).+(HDTV|WEB-DL|WEBRip).+
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_INCLUDE`

## `exclude`

List of regular expressions to exclude files.

To skip incomplete uploads, see the
[FAQ](../faq.md#how-can-i-avoid-downloading-incomplete-uploads).

!!! example "Config file"
    ```yaml
    download:
      exclude:
        - \.nfo$
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_EXCLUDE`

## `since`

Only download files created since the specified date in RFC3339 format.

!!! example "Config file"
    ```yaml
    download:
      since: 2019-02-01T18:50:05Z
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_SINCE`

## `retry`

Number of retries in case of download failure. (default: `3`)

!!! example "Config file"
    ```yaml
    download:
      retry: 3
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_RETRY`

## `concurrency`

Maximum number of simultaneous file downloads. (default: `1`, minimum: `1`)
Concurrent FTP operations use separate sessions, opened lazily and reused within
the run. SFTP workers share one SSH/SFTP connection. The number of download
workers is limited to the number of independent groups of files. Files sharing a
destination or database history key are processed in their original order by one
worker. Destination paths differing only in case are also grouped together for
filesystem compatibility.

With a value of `3` or more, subdirectories are also listed concurrently before
any download starts. This uses one connection less than the maximum, so that one
is free to reconnect if all of them drop. With FTP, every run on a source with
subdirectories can open that many sessions, even when there is nothing to
download. This pays off when a source has many directories. For a few
directories on a server with slow logins, it can take longer than listing them
one by one.

Choose a value within the server's per-user connection limit. If an additional
FTP session cannot be opened, FTPGrab logs a warning and continues with fewer
workers.

If opening an additional session times out, it is tried once more before FTPGrab
settles for fewer sessions. If several sessions were in use and all are lost,
FTPGrab tries for up to about 15 seconds to open a new one before giving up on
the rest of the run.

!!! example "Config file"
    ```yaml
    download:
      concurrency: 4
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_CONCURRENCY`

## `force`

Download matching files on every run, even if they already exist locally or are
recorded in the database. Existing destination files are overwritten.
(default: `false`)

The `include`, `exclude`, and `since` filters still apply. Downloads are still
recorded in the database, and database errors retain their usual behavior.
Disabling this option restores the usual checks against local files and history.

This is useful for files such as nightly backups that reuse the same filename.

!!! example "Config file"
    ```yaml
    download:
      force: true
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_FORCE`

## `hideSkipped`

Not display skipped downloads. (default: `false`)

!!! example "Config file"
    ```yaml
    download:
      hideSkipped: false
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_HIDESKIPPED`

## `tempFirst`

With `false`, temporary files are stored beside each destination. With `true`,
they are stored under `output`; destinations must be on the same filesystem.
(default: `false`)

Files reach their final paths only after a successful download.

!!! example "Config file"
    ```yaml
    download:
      tempFirst: false
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_TEMPFIRST`

## `createBaseDir`

Create basename of a FTP source path in the destination folder. This is highly recommended if you have multiple FTP
source paths to prevent overwriting. (default: `false`)

!!! warning
    Does not apply if `sources` is `/` only.

!!! example "Config file"
    ```yaml
    download:
      createBaseDir: false
    ```

!!! abstract "Environment variables"
    * `FTPGRAB_DOWNLOAD_CREATEBASEDIR`

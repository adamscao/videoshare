#!/bin/sh
# Daily copy of the database and config.yaml to the VM's own disk; the live
# database is on NFS. Uses SQLite's online backup, so the service keeps running.
set -eu
umask 077

APP=/home/adams/videoshare
DEST=/home/adams/backups/videoshare
KEEP=14

mkdir -p "$DEST"
out="$DEST/videoshare-$(date +%F).db"
sqlite3 -readonly "$APP/data/videoshare.db" ".timeout 10000" ".backup '$out.tmp'"
[ "$(sqlite3 "$out.tmp" 'PRAGMA integrity_check')" = ok ]
[ "$(sqlite3 "$out.tmp" 'SELECT count(*) > 0 FROM admins')" = 1 ]
gzip -c "$out.tmp" > "$out.gz.tmp"
mv "$out.gz.tmp" "$out.gz"
rm -f "$out.tmp"
cp -p "$APP/config.yaml" "$DEST/config.yaml"

# Only after a good backup: drop all but the newest $KEEP
ls -1 "$DEST"/videoshare-*.db.gz | sort -r | tail -n +$((KEEP + 1)) | xargs -r rm -f
echo "saved $out.gz"

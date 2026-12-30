#!/bin/sh
# Builds gossamer-bench: nothing but links, so it runs on the host's own /usr, mounted read-only.
set -e
d=$(mktemp -d); mkdir -p $d/etc/alternatives $d/tmp $d/usr $d/proc $d/sys $d/dev $d/root
for l in bin lib lib64 sbin; do ln -s usr/$l $d/$l; done
echo 'root:x:0:0:root:/root:/bin/sh' > $d/etc/passwd; echo 'hosts: files dns' > $d/etc/nsswitch.conf
cp /etc/ld.so.cache $d/etc/; cp -P /etc/alternatives/*.so* $d/etc/alternatives/ 2>/dev/null || true
tar -C $d -c . | docker import - gossamer-bench; rm -r $d

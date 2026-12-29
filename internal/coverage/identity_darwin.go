package coverage

/*
#include <sys/attr.h>
#include <sys/mount.h>
#include <fcntl.h>
#include <string.h>
#include <unistd.h>
#include <uuid/uuid.h>

// Volume attributes may require a descriptor for the mount root, not a subdirectory.
static int volume_uuid(int fd, unsigned char *out) {
	struct statfs vault, mount;
	if (fstatfs(fd, &vault) != 0) return 0;
	int root = open(vault.f_mntonname, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_CLOEXEC);
	if (root < 0) return 0;
	struct attrlist attrs = {
		.bitmapcount = ATTR_BIT_MAP_COUNT,
		.commonattr = ATTR_CMN_RETURNED_ATTRS,
		.volattr = ATTR_VOL_INFO | ATTR_VOL_UUID,
	};
	struct { uint32_t length; attribute_set_t returned; uuid_t uuid; } result = {0};
	int ok = fstatfs(root, &mount) == 0 &&
		memcmp(&vault.f_fsid, &mount.f_fsid, sizeof(fsid_t)) == 0 &&
		fgetattrlist(root, &attrs, &result, sizeof(result), 0) == 0 &&
		result.length == sizeof(result) && (result.returned.volattr & ATTR_VOL_UUID);
	close(root);
	if (ok) memcpy(out, result.uuid, sizeof(uuid_t));
	return ok;
}
*/
import "C"

import (
	"fmt"
	"os"
	"syscall"
)

// VaultIDVersion identifies the Darwin volume UUID binding.
const VaultIDVersion = "2"

func directoryID(path string) (string, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", ErrVaultUnavailable
	}
	defer closeReader(f)
	info, err := f.Stat()
	var uuid [16]byte
	if err != nil || !info.IsDir() || C.volume_uuid(C.int(f.Fd()), (*C.uchar)(&uuid[0])) == 0 || !SameFile(f, path) {
		return "", ErrVaultUnavailable
	}
	return vaultDigest(path, info.Sys().(*syscall.Stat_t), uuid[:])
}

func vaultDigest(path string, st *syscall.Stat_t, uuid []byte) (string, error) {
	if len(uuid) != 16 || [16]byte(uuid) == [16]byte{} || st.Ino == 0 {
		return "", ErrVaultUnavailable
	}
	return digest(fmt.Sprintf("v%s\x00%s\x00%x\x00%d", VaultIDVersion, path, uuid, st.Ino)), nil
}

/*
 * dqd-tar2ext4: pure-userspace streaming PAX tar -> ext4 populator using
 * libarchive + libext2fs.
 *
 * Reads a PAX/USTAR/GNU tar stream from stdin via libarchive and writes
 * directories, regular files, symlinks, hardlinks, char/block devices, FIFOs,
 * full 32-bit uid/gid, setuid/setgid/sticky bits, root "./" metadata, and all
 * binary PAX xattrs (security.selinux, security.capability, trusted.*, etc.)
 * directly into a pre-formatted ext4 image without root, mount, or host unpack.
 *
 * Usage: dqd-tar2ext4 <ext4-image-path>
 */
#define _GNU_SOURCE
#include <archive.h>
#include <archive_entry.h>
#include <errno.h>
#include <locale.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>
#include <unistd.h>

#include <ext2fs/ext2_fs.h>
#include <ext2fs/ext2fs.h>

#define IO_BUF_SIZE (64 * 1024)

static char *normalize_path(const char *raw) {
	if (!raw) return strdup("");
	while (*raw == '/') raw++;
	while (raw[0] == '.' && raw[1] == '/') {
		raw += 2;
		while (*raw == '/') raw++;
	}
	size_t len = strlen(raw);
	while (len > 0 && raw[len - 1] == '/') len--;
	if (len == 0 || (len == 1 && raw[0] == '.')) {
		return strdup("");
	}
	char *out = malloc(len + 1);
	if (!out) {
		perror("malloc");
		exit(1);
	}
	memcpy(out, raw, len);
	out[len] = '\0';
	return out;
}

static errcode_t link_with_expand(ext2_filsys fs, ext2_ino_t dir, const char *name, ext2_ino_t ino, int flags) {
	errcode_t err = ext2fs_link(fs, dir, name, ino, flags);
	if (err == EXT2_ET_DIR_NO_SPACE) {
		err = ext2fs_expand_dir(fs, dir);
		if (err) return err;
		err = ext2fs_link(fs, dir, name, ino, flags);
	}
	return err;
}

static void apply_inode_attrs(struct ext2_inode *inode, uint16_t ftype, uint16_t perm, uint32_t uid, uint32_t gid, int64_t mtime) {
	inode->i_mode = ftype | (perm & 07777);
	inode->i_uid = (uint16_t)(uid & 0xffff);
	inode->osd2.linux2.l_i_uid_high = (uint16_t)((uid >> 16) & 0xffff);
	inode->i_gid = (uint16_t)(gid & 0xffff);
	inode->osd2.linux2.l_i_gid_high = (uint16_t)((gid >> 16) & 0xffff);
	uint32_t ts = mtime < 0 ? 0 : (uint32_t)mtime;
	inode->i_atime = ts;
	inode->i_ctime = ts;
	inode->i_mtime = ts;
}

static errcode_t set_entry_xattrs(ext2_filsys fs, ext2_ino_t ino, struct archive_entry *entry) {
	if (archive_entry_xattr_count(entry) <= 0) return 0;

	struct ext2_xattr_handle *h = NULL;
	errcode_t err = ext2fs_xattrs_open(fs, ino, &h);
	if (err) return err;
	err = ext2fs_xattrs_read(h);
	if (err) {
		ext2fs_xattrs_close(&h);
		return err;
	}

	archive_entry_xattr_reset(entry);
	const char *name = NULL;
	const void *val = NULL;
	size_t val_len = 0;
	while (archive_entry_xattr_next(entry, &name, &val, &val_len) == ARCHIVE_OK) {
		if (!name || name[0] == '\0') continue;
		err = ext2fs_xattr_set(h, name, val, val_len);
		if (err) {
			ext2fs_xattrs_close(&h);
			return err;
		}
	}

	err = ext2fs_xattrs_write(h);
	errcode_t cerr = ext2fs_xattrs_close(&h);
	return err ? err : cerr;
}

static errcode_t ensure_dir_path(ext2_filsys fs, const char *rel_dir, ext2_ino_t *out_ino) {
	if (!rel_dir || rel_dir[0] == '\0') {
		*out_ino = EXT2_ROOT_INO;
		return 0;
	}
	ext2_ino_t cur = EXT2_ROOT_INO;
	char *copy = strdup(rel_dir);
	if (!copy) return ENOMEM;

	char *saveptr = NULL;
	for (char *tok = strtok_r(copy, "/", &saveptr); tok != NULL; tok = strtok_r(NULL, "/", &saveptr)) {
		if (tok[0] == '\0' || strcmp(tok, ".") == 0) continue;
		ext2_ino_t child = 0;
		errcode_t err = ext2fs_lookup(fs, cur, tok, (int)strlen(tok), NULL, &child);
		if (err == EXT2_ET_FILE_NOT_FOUND) {
			err = ext2fs_mkdir(fs, cur, 0, tok);
			if (err == EXT2_ET_DIR_NO_SPACE) {
				err = ext2fs_expand_dir(fs, cur);
				if (!err) err = ext2fs_mkdir(fs, cur, 0, tok);
			}
			if (err) {
				free(copy);
				return err;
			}
			err = ext2fs_lookup(fs, cur, tok, (int)strlen(tok), NULL, &child);
			if (err) {
				free(copy);
				return err;
			}
			struct ext2_inode inode;
			memset(&inode, 0, sizeof(inode));
			if ((err = ext2fs_read_inode(fs, child, &inode)) == 0) {
				apply_inode_attrs(&inode, LINUX_S_IFDIR, 0755, 0, 0, 0);
				err = ext2fs_write_inode(fs, child, &inode);
			}
			if (err) {
				free(copy);
				return err;
			}
		} else if (err) {
			free(copy);
			return err;
		}
		cur = child;
	}
	free(copy);
	*out_ino = cur;
	return 0;
}

static errcode_t split_parent_name(ext2_filsys fs, const char *norm_path, ext2_ino_t *parent_ino, const char **base_name) {
	const char *slash = strrchr(norm_path, '/');
	if (!slash) {
		*parent_ino = EXT2_ROOT_INO;
		*base_name = norm_path;
		return 0;
	}
	size_t dir_len = (size_t)(slash - norm_path);
	char *dir = malloc(dir_len + 1);
	if (!dir) return ENOMEM;
	memcpy(dir, norm_path, dir_len);
	dir[dir_len] = '\0';
	errcode_t err = ensure_dir_path(fs, dir, parent_ino);
	free(dir);
	*base_name = slash + 1;
	return err;
}

static errcode_t unlink_if_exists(ext2_filsys fs, ext2_ino_t parent, const char *name) {
	ext2_ino_t existing = 0;
	errcode_t err = ext2fs_lookup(fs, parent, name, (int)strlen(name), NULL, &existing);
	if (err == EXT2_ET_FILE_NOT_FOUND) return 0;
	if (err) return err;

	err = ext2fs_unlink(fs, parent, name, existing, 0);
	if (err) return err;

	struct ext2_inode einode;
	memset(&einode, 0, sizeof(einode));
	err = ext2fs_read_inode(fs, existing, &einode);
	if (err) return err;
	if (LINUX_S_ISDIR(einode.i_mode)) return 0;

	if (einode.i_links_count > 1) {
		einode.i_links_count--;
		return ext2fs_write_inode(fs, existing, &einode);
	}
	/* Last link removed: release data blocks, xattr block, and inode so e2fsck stays clean. */
	if (ext2fs_inode_has_valid_blocks2(fs, &einode)) {
		err = ext2fs_punch(fs, existing, &einode, NULL, 0, ~0ULL);
		if (err) return err;
		err = ext2fs_read_inode(fs, existing, &einode);
		if (err) return err;
	}
	blk64_t acl_blk = ext2fs_file_acl_block(fs, &einode);
	if (acl_blk != 0) {
		ext2fs_file_acl_block_set(fs, &einode, 0);
		ext2fs_block_alloc_stats2(fs, acl_blk, -1);
	}
	einode.i_links_count = 0;
	einode.i_dtime = 1;
	err = ext2fs_write_inode(fs, existing, &einode);
	if (err) return err;
	ext2fs_inode_alloc_stats2(fs, existing, -1, 0);
	return 0;
}

static errcode_t populate_regular_file(
	ext2_filsys fs,
	ext2_ino_t parent,
	const char *name,
	struct archive *a,
	struct archive_entry *entry,
	uint16_t perm,
	uint32_t uid,
	uint32_t gid,
	int64_t mtime,
	unsigned char *io_buf
) {
	errcode_t err = unlink_if_exists(fs, parent, name);
	if (err) return err;

	ext2_ino_t ino = 0;
	err = ext2fs_new_inode(fs, parent, LINUX_S_IFREG | (perm & 07777), 0, &ino);
	if (err) return err;

	struct ext2_inode inode;
	memset(&inode, 0, sizeof(inode));
	apply_inode_attrs(&inode, LINUX_S_IFREG, perm, uid, gid, mtime);
	inode.i_links_count = 1;
	err = ext2fs_write_new_inode(fs, ino, &inode);
	if (err) return err;

	err = link_with_expand(fs, parent, name, ino, EXT2_FT_REG_FILE);
	if (err) return err;
	ext2fs_inode_alloc_stats2(fs, ino, +1, 0);

	/*
	 * Initialize a valid empty ext3_extent_header (eh_magic=0xf30a) on disk
	 * via libext2fs before writing any file data so 0-byte regular files do not
	 * retain EXT4_EXTENTS_FL on an all-zero i_block[] (matching e2fsprogs
	 * mke2fs -d).
	 */
	if (ext2fs_has_feature_extents(fs->super)) {
		ext2_extent_handle_t handle = NULL;
		inode.i_flags &= ~((uint32_t)EXT4_EXTENTS_FL);
		err = ext2fs_extent_open2(fs, ino, &inode, &handle);
		if (err) return err;
		ext2fs_extent_free(handle);
	}

	int64_t entry_size = archive_entry_size(entry);
	if (entry_size > 0) {
		ext2_file_t efile = NULL;
		err = ext2fs_file_open(fs, ino, EXT2_FILE_WRITE, &efile);
		if (err) return err;

		uint64_t total = 0;
		for (;;) {
			la_ssize_t r = archive_read_data(a, io_buf, IO_BUF_SIZE);
			if (r == 0) break;
			if (r < 0) {
				ext2fs_file_close(efile);
				return EIO;
			}
			size_t off = 0;
			while (off < (size_t)r) {
				unsigned int written = 0;
				err = ext2fs_file_write(efile, io_buf + off, (unsigned int)((size_t)r - off), &written);
				if (err) {
					ext2fs_file_close(efile);
					return err;
				}
				off += written;
			}
			total += (uint64_t)r;
		}
		err = ext2fs_file_set_size2(efile, total);
		errcode_t cerr = ext2fs_file_close(efile);
		if (err) return err;
		if (cerr) return cerr;
	}

	/* Re-apply timestamps & mode after file write and write all PAX xattrs. */
	memset(&inode, 0, sizeof(inode));
	err = ext2fs_read_inode(fs, ino, &inode);
	if (err) return err;
	apply_inode_attrs(&inode, LINUX_S_IFREG, perm, uid, gid, mtime);
	err = ext2fs_write_inode(fs, ino, &inode);
	if (err) return err;

	return set_entry_xattrs(fs, ino, entry);
}

static errcode_t populate_special_node(
	ext2_filsys fs,
	ext2_ino_t parent,
	const char *name,
	struct archive_entry *entry,
	uint16_t ftype,
	int dir_ft,
	uint16_t perm,
	uint32_t uid,
	uint32_t gid,
	int64_t mtime
) {
	errcode_t err = unlink_if_exists(fs, parent, name);
	if (err) return err;

	ext2_ino_t ino = 0;
	err = ext2fs_new_inode(fs, parent, ftype | (perm & 07777), 0, &ino);
	if (err) return err;

	struct ext2_inode inode;
	memset(&inode, 0, sizeof(inode));
	apply_inode_attrs(&inode, ftype, perm, uid, gid, mtime);
	inode.i_links_count = 1;
	if (ftype == LINUX_S_IFCHR || ftype == LINUX_S_IFBLK) {
		uint32_t maj = (uint32_t)archive_entry_rdevmajor(entry);
		uint32_t min = (uint32_t)archive_entry_rdevminor(entry);
		if (maj < 256 && min < 256) {
			inode.i_block[0] = (maj << 8) | min;
		} else {
			inode.i_block[1] = (min & 0xff) | (maj << 8) | ((min & ~0xffU) << 12);
		}
	}
	err = ext2fs_write_new_inode(fs, ino, &inode);
	if (err) return err;

	err = link_with_expand(fs, parent, name, ino, dir_ft);
	if (err) return err;
	ext2fs_inode_alloc_stats2(fs, ino, +1, 0);

	return set_entry_xattrs(fs, ino, entry);
}

static errcode_t populate_hardlink(ext2_filsys fs, ext2_ino_t parent, const char *name, const char *raw_target) {
	char *norm_target = normalize_path(raw_target);
	ext2_ino_t target_ino = 0;
	errcode_t err = ext2fs_namei(fs, EXT2_ROOT_INO, EXT2_ROOT_INO, norm_target, &target_ino);
	free(norm_target);
	if (err) return err;

	err = unlink_if_exists(fs, parent, name);
	if (err) return err;

	/* Preserve target inode's mode/uid/gid/xattrs untouched; only bump link count. */
	struct ext2_inode tinode;
	memset(&tinode, 0, sizeof(tinode));
	err = ext2fs_read_inode(fs, target_ino, &tinode);
	if (err) return err;

	int ft = EXT2_FT_REG_FILE;
	if (LINUX_S_ISLNK(tinode.i_mode)) ft = EXT2_FT_SYMLINK;
	else if (LINUX_S_ISCHR(tinode.i_mode)) ft = EXT2_FT_CHRDEV;
	else if (LINUX_S_ISBLK(tinode.i_mode)) ft = EXT2_FT_BLKDEV;
	else if (LINUX_S_ISFIFO(tinode.i_mode)) ft = EXT2_FT_FIFO;

	err = link_with_expand(fs, parent, name, target_ino, ft);
	if (err) return err;

	tinode.i_links_count++;
	return ext2fs_write_inode(fs, target_ino, &tinode);
}

int main(int argc, char **argv) {
	if (argc != 2) {
		fprintf(stderr, "Usage: %s <ext4-image-path>\n", argv[0]);
		return 2;
	}
	/* Enable UTF-8 locale (built into musl/glibc) so libarchive preserves non-ASCII
	 * UTF-8 filenames and symlink targets (e.g. CA certificates in /etc/ssl/certs). */
	if (!setlocale(LC_ALL, "C.UTF-8")) {
		setlocale(LC_ALL, "");
	}

	ext2_filsys fs = NULL;
	errcode_t err = ext2fs_open(argv[1], EXT2_FLAG_RW, 0, 0, unix_io_manager, &fs);
	if (err) {
		fprintf(stderr, "dqd-tar2ext4: ext2fs_open(%s): %s\n", argv[1], error_message(err));
		return 1;
	}
	err = ext2fs_read_inode_bitmap(fs);
	if (!err) err = ext2fs_read_block_bitmap(fs);
	if (err) {
		fprintf(stderr, "dqd-tar2ext4: read bitmaps: %s\n", error_message(err));
		ext2fs_close(fs);
		return 1;
	}

	struct archive *a = archive_read_new();
	if (!a) {
		fprintf(stderr, "dqd-tar2ext4: archive_read_new failed\n");
		ext2fs_close(fs);
		return 1;
	}
	archive_read_support_format_tar(a);
	if (archive_read_open_fd(a, STDIN_FILENO, IO_BUF_SIZE) != ARCHIVE_OK) {
		fprintf(stderr, "dqd-tar2ext4: archive_read_open_fd: %s\n", archive_error_string(a));
		archive_read_free(a);
		ext2fs_close(fs);
		return 1;
	}

	unsigned char *io_buf = malloc(IO_BUF_SIZE);
	if (!io_buf) {
		perror("malloc");
		archive_read_free(a);
		ext2fs_close(fs);
		return 1;
	}

	struct archive_entry *entry = NULL;
	int r;
	while ((r = archive_read_next_header(a, &entry)) == ARCHIVE_OK || r == ARCHIVE_WARN) {
		if (r == ARCHIVE_WARN && archive_error_string(a)) {
			fprintf(stderr, "dqd-tar2ext4: warn: %s\n", archive_error_string(a));
		}
		char *norm_path = normalize_path(archive_entry_pathname(entry));
		uint16_t perm = (uint16_t)(archive_entry_mode(entry) & 07777);
		uint32_t uid = (uint32_t)archive_entry_uid(entry);
		uint32_t gid = (uint32_t)archive_entry_gid(entry);
		int64_t mtime = (int64_t)archive_entry_mtime(entry);
		const char *hl = archive_entry_hardlink(entry);
		mode_t ftype = archive_entry_filetype(entry);

		if (norm_path[0] == '\0') {
			if (ftype == AE_IFDIR) {
				struct ext2_inode root_inode;
				memset(&root_inode, 0, sizeof(root_inode));
				err = ext2fs_read_inode(fs, EXT2_ROOT_INO, &root_inode);
				if (!err) {
					apply_inode_attrs(&root_inode, LINUX_S_IFDIR, perm, uid, gid, mtime);
					err = ext2fs_write_inode(fs, EXT2_ROOT_INO, &root_inode);
				}
				if (!err) err = set_entry_xattrs(fs, EXT2_ROOT_INO, entry);
			}
		} else {
			ext2_ino_t parent = 0;
			const char *base = NULL;
			err = split_parent_name(fs, norm_path, &parent, &base);
			if (!err) {
				if (hl != NULL) {
					err = populate_hardlink(fs, parent, base, hl);
				} else {
					switch (ftype) {
					case AE_IFDIR: {
						ext2_ino_t dir_ino = 0;
						err = ensure_dir_path(fs, norm_path, &dir_ino);
						if (!err) {
							struct ext2_inode dinode;
							memset(&dinode, 0, sizeof(dinode));
							err = ext2fs_read_inode(fs, dir_ino, &dinode);
							if (!err) {
								apply_inode_attrs(&dinode, LINUX_S_IFDIR, perm, uid, gid, mtime);
								err = ext2fs_write_inode(fs, dir_ino, &dinode);
							}
							if (!err) err = set_entry_xattrs(fs, dir_ino, entry);
						}
						break;
					}
					case AE_IFREG:
						err = populate_regular_file(fs, parent, base, a, entry, perm, uid, gid, mtime, io_buf);
						break;
					case AE_IFLNK: {
						const char *sym_target = archive_entry_symlink(entry);
						if (!sym_target) sym_target = "";
						err = unlink_if_exists(fs, parent, base);
						if (!err) {
							err = ext2fs_symlink(fs, parent, 0, base, sym_target);
							if (err == EXT2_ET_DIR_NO_SPACE) {
								err = ext2fs_expand_dir(fs, parent);
								if (!err) err = ext2fs_symlink(fs, parent, 0, base, sym_target);
							}
						}
						if (!err) {
							ext2_ino_t sym_ino = 0;
							err = ext2fs_lookup(fs, parent, base, (int)strlen(base), NULL, &sym_ino);
							if (!err) {
								struct ext2_inode sinode;
								memset(&sinode, 0, sizeof(sinode));
								err = ext2fs_read_inode(fs, sym_ino, &sinode);
								if (!err) {
									apply_inode_attrs(&sinode, LINUX_S_IFLNK, 0777, uid, gid, mtime);
									err = ext2fs_write_inode(fs, sym_ino, &sinode);
								}
								if (!err) err = set_entry_xattrs(fs, sym_ino, entry);
							}
						}
						break;
					}
					case AE_IFCHR:
						err = populate_special_node(fs, parent, base, entry, LINUX_S_IFCHR, EXT2_FT_CHRDEV, perm, uid, gid, mtime);
						break;
					case AE_IFBLK:
						err = populate_special_node(fs, parent, base, entry, LINUX_S_IFBLK, EXT2_FT_BLKDEV, perm, uid, gid, mtime);
						break;
					case AE_IFIFO:
						err = populate_special_node(fs, parent, base, entry, LINUX_S_IFIFO, EXT2_FT_FIFO, perm, uid, gid, mtime);
						break;
					case AE_IFSOCK:
						err = populate_special_node(fs, parent, base, entry, LINUX_S_IFSOCK, EXT2_FT_SOCK, perm, uid, gid, mtime);
						break;
					default:
						/* Skip unsupported entry types cleanly. */
						break;
					}
				}
			}
		}

		if (err) {
			fprintf(stderr, "dqd-tar2ext4: entry \"%s\": %s\n", norm_path, error_message(err));
			free(norm_path);
			break;
		}
		free(norm_path);
	}

	if (!err && r != ARCHIVE_EOF) {
		fprintf(stderr, "dqd-tar2ext4: tar read error: %s\n", archive_error_string(a));
		err = EIO;
	}
	archive_read_free(a);

	/* Drain any trailing zero blocks to EOF so piped tar writers never hit EPIPE. */
	if (!err) {
		while (read(STDIN_FILENO, io_buf, IO_BUF_SIZE) > 0) {}
	}
	free(io_buf);

	errcode_t cerr = ext2fs_close(fs);
	if (err) return 1;
	if (cerr) {
		fprintf(stderr, "dqd-tar2ext4: ext2fs_close: %s\n", error_message(cerr));
		return 1;
	}
	return 0;
}

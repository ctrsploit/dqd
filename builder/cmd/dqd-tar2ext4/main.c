/*
 * dqd-tar2ext4: pure-userspace streaming PAX tar -> ext4 populator using libext2fs.
 *
 * Reads a PAX/USTAR tar stream from stdin and writes directories, regular files,
 * symlinks, hardlinks, char/block devices, FIFOs, full 32-bit uid/gid, setuid/
 * setgid/sticky bits, and binary PAX xattrs (SCHILY.xattr.*) directly into a
 * pre-formatted ext4 image file without root, mount, losetup, or host unpacking.
 *
 * Usage: dqd-tar2ext4 <ext4-image-path>
 */
#define _GNU_SOURCE
#include <errno.h>
#include <stdint.h>
#include <stdio.h>
#include <stdlib.h>
#include <string.h>
#include <sys/stat.h>

#include <ext2fs/ext2_fs.h>
#include <ext2fs/ext2fs.h>

#define TAR_BLOCK 512
#define IO_BUF_SIZE (64 * 1024)

struct tar_header {
	char name[100];
	char mode[8];
	char uid[8];
	char gid[8];
	char size[12];
	char mtime[12];
	char chksum[8];
	char typeflag;
	char linkname[100];
	char magic[6];
	char version[2];
	char uname[32];
	char gname[32];
	char devmajor[8];
	char devminor[8];
	char prefix[155];
	char pad[12];
};

struct xattr_kv {
	char *key;
	unsigned char *val;
	size_t val_len;
};

struct pax_meta {
	char *path;
	char *linkpath;
	int has_size;
	uint64_t size;
	int has_uid;
	uint32_t uid;
	int has_gid;
	uint32_t gid;
	int has_mtime;
	int64_t mtime;
	struct xattr_kv *xattrs;
	size_t xattr_count;
	size_t xattr_cap;
};

static void pax_reset(struct pax_meta *p) {
	free(p->path);
	free(p->linkpath);
	for (size_t i = 0; i < p->xattr_count; i++) {
		free(p->xattrs[i].key);
		free(p->xattrs[i].val);
	}
	free(p->xattrs);
	memset(p, 0, sizeof(*p));
}

static void pax_add_xattr(struct pax_meta *p, const char *key, const unsigned char *val, size_t len) {
	for (size_t i = 0; i < p->xattr_count; i++) {
		if (strcmp(p->xattrs[i].key, key) == 0) {
			free(p->xattrs[i].val);
			p->xattrs[i].val = malloc(len ? len : 1);
			if (!p->xattrs[i].val) {
				perror("malloc");
				exit(1);
			}
			if (len) memcpy(p->xattrs[i].val, val, len);
			p->xattrs[i].val_len = len;
			return;
		}
	}
	if (p->xattr_count == p->xattr_cap) {
		size_t ncap = p->xattr_cap ? p->xattr_cap * 2 : 8;
		struct xattr_kv *nx = realloc(p->xattrs, ncap * sizeof(*nx));
		if (!nx) {
			perror("realloc");
			exit(1);
		}
		p->xattrs = nx;
		p->xattr_cap = ncap;
	}
	p->xattrs[p->xattr_count].key = strdup(key);
	p->xattrs[p->xattr_count].val = malloc(len ? len : 1);
	if (!p->xattrs[p->xattr_count].key || !p->xattrs[p->xattr_count].val) {
		perror("malloc");
		exit(1);
	}
	if (len) memcpy(p->xattrs[p->xattr_count].val, val, len);
	p->xattrs[p->xattr_count].val_len = len;
	p->xattr_count++;
}

static int read_exact(FILE *fp, void *buf, size_t n) {
	unsigned char *p = (unsigned char *)buf;
	size_t got = 0;
	while (got < n) {
		size_t r = fread(p + got, 1, n - got, fp);
		if (r == 0) {
			if (got == 0 && feof(fp)) return 0; /* clean EOF */
			return -1;
		}
		got += r;
	}
	return 1;
}

static int skip_exact(FILE *fp, uint64_t n) {
	unsigned char buf[4096];
	while (n > 0) {
		size_t chunk = n > sizeof(buf) ? sizeof(buf) : (size_t)n;
		if (read_exact(fp, buf, chunk) != 1) return -1;
		n -= chunk;
	}
	return 0;
}

static uint64_t parse_octal(const char *s, size_t n) {
	/* Handle GNU base-256 binary extension (high bit set). */
	if (n > 0 && ((unsigned char)s[0] & 0x80)) {
		uint64_t v = (unsigned char)s[0] & 0x7f;
		for (size_t i = 1; i < n; i++) {
			v = (v << 8) | (unsigned char)s[i];
		}
		return v;
	}
	uint64_t v = 0;
	size_t i = 0;
	while (i < n && (s[i] == ' ' || s[i] == '\0')) i++;
	for (; i < n && s[i] >= '0' && s[i] <= '7'; i++) {
		v = (v << 3) | (uint64_t)(s[i] - '0');
	}
	return v;
}

static int is_zero_block(const unsigned char *blk) {
	for (size_t i = 0; i < TAR_BLOCK; i++) {
		if (blk[i] != 0) return 0;
	}
	return 1;
}

static int parse_pax_records(const unsigned char *data, size_t len, struct pax_meta *p) {
	size_t pos = 0;
	while (pos < len) {
		size_t start = pos;
		size_t rec_len = 0;
		while (pos < len && data[pos] >= '0' && data[pos] <= '9') {
			rec_len = rec_len * 10 + (size_t)(data[pos] - '0');
			pos++;
		}
		if (pos >= len || data[pos] != ' ' || rec_len < (pos - start) + 1 || start + rec_len > len) {
			return -1;
		}
		pos++; /* skip space */
		size_t rec_end = start + rec_len;
		size_t val_end = rec_end;
		if (val_end > pos && data[val_end - 1] == '\n') {
			val_end--;
		}
		const unsigned char *eq = memchr(data + pos, '=', val_end - pos);
		if (!eq) {
			pos = rec_end;
			continue;
		}
		size_t key_len = (size_t)(eq - (data + pos));
		const unsigned char *val = eq + 1;
		size_t val_len = (size_t)((data + val_end) - val);

		char *key = malloc(key_len + 1);
		if (!key) {
			perror("malloc");
			exit(1);
		}
		memcpy(key, data + pos, key_len);
		key[key_len] = '\0';

		if (strcmp(key, "path") == 0) {
			free(p->path);
			p->path = malloc(val_len + 1);
			if (!p->path) {
				perror("malloc");
				exit(1);
			}
			memcpy(p->path, val, val_len);
			p->path[val_len] = '\0';
		} else if (strcmp(key, "linkpath") == 0) {
			free(p->linkpath);
			p->linkpath = malloc(val_len + 1);
			if (!p->linkpath) {
				perror("malloc");
				exit(1);
			}
			memcpy(p->linkpath, val, val_len);
			p->linkpath[val_len] = '\0';
		} else if (strcmp(key, "size") == 0) {
			char tmp[64];
			size_t cp = val_len < sizeof(tmp) - 1 ? val_len : sizeof(tmp) - 1;
			memcpy(tmp, val, cp);
			tmp[cp] = '\0';
			p->size = strtoull(tmp, NULL, 10);
			p->has_size = 1;
		} else if (strcmp(key, "uid") == 0) {
			char tmp[64];
			size_t cp = val_len < sizeof(tmp) - 1 ? val_len : sizeof(tmp) - 1;
			memcpy(tmp, val, cp);
			tmp[cp] = '\0';
			p->uid = (uint32_t)strtoul(tmp, NULL, 10);
			p->has_uid = 1;
		} else if (strcmp(key, "gid") == 0) {
			char tmp[64];
			size_t cp = val_len < sizeof(tmp) - 1 ? val_len : sizeof(tmp) - 1;
			memcpy(tmp, val, cp);
			tmp[cp] = '\0';
			p->gid = (uint32_t)strtoul(tmp, NULL, 10);
			p->has_gid = 1;
		} else if (strcmp(key, "mtime") == 0) {
			char tmp[64];
			size_t cp = val_len < sizeof(tmp) - 1 ? val_len : sizeof(tmp) - 1;
			memcpy(tmp, val, cp);
			tmp[cp] = '\0';
			p->mtime = strtoll(tmp, NULL, 10);
			p->has_mtime = 1;
		} else if (strncmp(key, "SCHILY.xattr.", 13) == 0 && key[13] != '\0') {
			pax_add_xattr(p, key + 13, val, val_len);
		}

		free(key);
		pos = rec_end;
	}
	return 0;
}

static char *normalize_path(const char *raw) {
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

static errcode_t set_inode_xattrs(ext2_filsys fs, ext2_ino_t ino, const struct pax_meta *pax) {
	if (!pax || pax->xattr_count == 0) return 0;
	struct ext2_xattr_handle *h = NULL;
	errcode_t err = ext2fs_xattrs_open(fs, ino, &h);
	if (err) return err;
	err = ext2fs_xattrs_read(h);
	if (err) {
		ext2fs_xattrs_close(&h);
		return err;
	}
	for (size_t i = 0; i < pax->xattr_count; i++) {
		err = ext2fs_xattr_set(h, pax->xattrs[i].key, pax->xattrs[i].val, pax->xattrs[i].val_len);
		if (err) {
			ext2fs_xattrs_close(&h);
			return err;
		}
	}
	err = ext2fs_xattrs_write(h);
	errcode_t cerr = ext2fs_xattrs_close(&h);
	return err ? err : cerr;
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
	if (LINUX_S_ISDIR(einode.i_mode)) {
		return 0;
	}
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
	uint16_t perm,
	uint32_t uid,
	uint32_t gid,
	int64_t mtime,
	uint64_t size,
	const struct pax_meta *pax,
	FILE *fp,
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
	if (ext2fs_has_feature_extents(fs->super)) {
		inode.i_flags |= EXT4_EXTENTS_FL;
	}
	err = ext2fs_write_new_inode(fs, ino, &inode);
	if (err) return err;

	err = link_with_expand(fs, parent, name, ino, EXT2_FT_REG_FILE);
	if (err) return err;
	ext2fs_inode_alloc_stats2(fs, ino, +1, 0);

	if (size > 0) {
		ext2_file_t efile = NULL;
		err = ext2fs_file_open(fs, ino, EXT2_FILE_WRITE, &efile);
		if (err) return err;

		uint64_t rem = size;
		while (rem > 0) {
			size_t chunk = rem > IO_BUF_SIZE ? IO_BUF_SIZE : (size_t)rem;
			if (read_exact(fp, io_buf, chunk) != 1) {
				ext2fs_file_close(efile);
				return EIO;
			}
			unsigned int written = 0;
			size_t off = 0;
			while (off < chunk) {
				err = ext2fs_file_write(efile, io_buf + off, (unsigned int)(chunk - off), &written);
				if (err) {
					ext2fs_file_close(efile);
					return err;
				}
				off += written;
			}
			rem -= chunk;
		}
		err = ext2fs_file_set_size2(efile, size);
		errcode_t cerr = ext2fs_file_close(efile);
		if (err) return err;
		if (cerr) return cerr;
	}

	/* Re-apply timestamps & mode after file write and write xattrs. */
	memset(&inode, 0, sizeof(inode));
	err = ext2fs_read_inode(fs, ino, &inode);
	if (err) return err;
	apply_inode_attrs(&inode, LINUX_S_IFREG, perm, uid, gid, mtime);
	err = ext2fs_write_inode(fs, ino, &inode);
	if (err) return err;

	return set_inode_xattrs(fs, ino, pax);
}

static errcode_t populate_special_node(
	ext2_filsys fs,
	ext2_ino_t parent,
	const char *name,
	uint16_t ftype,
	int dir_ft,
	uint16_t perm,
	uint32_t uid,
	uint32_t gid,
	int64_t mtime,
	uint32_t devmajor,
	uint32_t devminor,
	const struct pax_meta *pax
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
		if (devmajor < 256 && devminor < 256) {
			inode.i_block[0] = (devmajor << 8) | devminor;
		} else {
			inode.i_block[1] = (devminor & 0xff) | (devmajor << 8) | ((devminor & ~0xffU) << 12);
		}
	}
	err = ext2fs_write_new_inode(fs, ino, &inode);
	if (err) return err;

	err = link_with_expand(fs, parent, name, ino, dir_ft);
	if (err) return err;
	ext2fs_inode_alloc_stats2(fs, ino, +1, 0);

	return set_inode_xattrs(fs, ino, pax);
}

int main(int argc, char **argv) {
	if (argc != 2) {
		fprintf(stderr, "Usage: %s <ext4-image-path>\n", argv[0]);
		return 2;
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

	unsigned char *io_buf = malloc(IO_BUF_SIZE);
	if (!io_buf) {
		perror("malloc");
		ext2fs_close(fs);
		return 1;
	}

	struct pax_meta next_pax;
	memset(&next_pax, 0, sizeof(next_pax));
	char *gnu_longname = NULL;
	char *gnu_longlink = NULL;

	struct tar_header hdr;
	while (1) {
		int rc = read_exact(stdin, &hdr, TAR_BLOCK);
		if (rc == 0) break;
		if (rc < 0) {
			fprintf(stderr, "dqd-tar2ext4: unexpected EOF reading tar header\n");
			err = EIO;
			break;
		}
		if (is_zero_block((const unsigned char *)&hdr)) {
			/* End of archive: drain trailing zero block(s) to EOF to avoid EPIPE. */
			while (fread(io_buf, 1, IO_BUF_SIZE, stdin) > 0) {}
			break;
		}

		uint64_t raw_size = parse_octal(hdr.size, sizeof(hdr.size));
		uint64_t pad = (TAR_BLOCK - (raw_size % TAR_BLOCK)) % TAR_BLOCK;

		/* Metadata pseudo-entries (PAX x/g, GNU L/K). */
		if (hdr.typeflag == 'x' || hdr.typeflag == 'g' || hdr.typeflag == 'L' || hdr.typeflag == 'K') {
			unsigned char *meta = malloc((size_t)raw_size + 1);
			if (!meta) {
				perror("malloc");
				err = ENOMEM;
				break;
			}
			if (raw_size > 0 && read_exact(stdin, meta, (size_t)raw_size) != 1) {
				free(meta);
				fprintf(stderr, "dqd-tar2ext4: unexpected EOF reading metadata payload\n");
				err = EIO;
				break;
			}
			meta[raw_size] = '\0';
			if (pad > 0 && skip_exact(stdin, pad) != 0) {
				free(meta);
				err = EIO;
				break;
			}
			if (hdr.typeflag == 'x') {
				if (parse_pax_records(meta, (size_t)raw_size, &next_pax) != 0) {
					free(meta);
					fprintf(stderr, "dqd-tar2ext4: corrupt PAX header\n");
					err = EINVAL;
					break;
				}
			} else if (hdr.typeflag == 'L') {
				free(gnu_longname);
				gnu_longname = (char *)meta;
				meta = NULL;
			} else if (hdr.typeflag == 'K') {
				free(gnu_longlink);
				gnu_longlink = (char *)meta;
				meta = NULL;
			}
			free(meta);
			continue;
		}

		/* Assemble path and linkname with precedence: PAX > GNU > USTAR. */
		char ustar_path[257];
		if (hdr.prefix[0] != '\0') {
			snprintf(ustar_path, sizeof(ustar_path), "%.155s/%.100s", hdr.prefix, hdr.name);
		} else {
			snprintf(ustar_path, sizeof(ustar_path), "%.100s", hdr.name);
		}
		const char *raw_path = next_pax.path ? next_pax.path : (gnu_longname ? gnu_longname : ustar_path);

		char ustar_link[101];
		snprintf(ustar_link, sizeof(ustar_link), "%.100s", hdr.linkname);
		const char *raw_link = next_pax.linkpath ? next_pax.linkpath : (gnu_longlink ? gnu_longlink : ustar_link);

		uint64_t size = next_pax.has_size ? next_pax.size : raw_size;
		pad = (TAR_BLOCK - (size % TAR_BLOCK)) % TAR_BLOCK;
		uint16_t perm = (uint16_t)(parse_octal(hdr.mode, sizeof(hdr.mode)) & 07777);
		uint32_t uid = next_pax.has_uid ? next_pax.uid : (uint32_t)parse_octal(hdr.uid, sizeof(hdr.uid));
		uint32_t gid = next_pax.has_gid ? next_pax.gid : (uint32_t)parse_octal(hdr.gid, sizeof(hdr.gid));
		int64_t mtime = next_pax.has_mtime ? next_pax.mtime : (int64_t)parse_octal(hdr.mtime, sizeof(hdr.mtime));
		uint32_t devmajor = (uint32_t)parse_octal(hdr.devmajor, sizeof(hdr.devmajor));
		uint32_t devminor = (uint32_t)parse_octal(hdr.devminor, sizeof(hdr.devminor));

		char *norm_path = normalize_path(raw_path);
		char type = hdr.typeflag;
		if (type == '\0') type = '0';

		if (norm_path[0] == '\0') {
			/* Root directory entry ("." or "./"): apply root attributes & xattrs. */
			if (type == '5') {
				struct ext2_inode root_inode;
				memset(&root_inode, 0, sizeof(root_inode));
				err = ext2fs_read_inode(fs, EXT2_ROOT_INO, &root_inode);
				if (!err) {
					apply_inode_attrs(&root_inode, LINUX_S_IFDIR, perm, uid, gid, mtime);
					err = ext2fs_write_inode(fs, EXT2_ROOT_INO, &root_inode);
				}
				if (!err) err = set_inode_xattrs(fs, EXT2_ROOT_INO, &next_pax);
			}
			if (size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
		} else {
			ext2_ino_t parent = 0;
			const char *base = NULL;
			err = split_parent_name(fs, norm_path, &parent, &base);
			if (!err) {
				switch (type) {
				case '5': { /* Directory */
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
						if (!err) err = set_inode_xattrs(fs, dir_ino, &next_pax);
					}
					if (!err && size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				}
				case '0': { /* Regular file */
					err = populate_regular_file(fs, parent, base, perm, uid, gid, mtime, size, &next_pax, stdin, io_buf);
					if (!err && pad > 0 && skip_exact(stdin, pad) != 0) err = EIO;
					break;
				}
				case '2': { /* Symlink */
					err = unlink_if_exists(fs, parent, base);
					if (!err) {
						err = ext2fs_symlink(fs, parent, 0, base, raw_link);
						if (err == EXT2_ET_DIR_NO_SPACE) {
							err = ext2fs_expand_dir(fs, parent);
							if (!err) err = ext2fs_symlink(fs, parent, 0, base, raw_link);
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
							if (!err) err = set_inode_xattrs(fs, sym_ino, &next_pax);
						}
					}
					if (!err && size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				}
				case '1': { /* Hardlink */
					char *norm_target = normalize_path(raw_link);
					ext2_ino_t target_ino = 0;
					err = ext2fs_namei(fs, EXT2_ROOT_INO, EXT2_ROOT_INO, norm_target, &target_ino);
					free(norm_target);
					if (!err) err = unlink_if_exists(fs, parent, base);
					if (!err) {
						struct ext2_inode tinode;
						memset(&tinode, 0, sizeof(tinode));
						err = ext2fs_read_inode(fs, target_ino, &tinode);
						if (!err) {
							int ft = EXT2_FT_REG_FILE;
							if (LINUX_S_ISLNK(tinode.i_mode)) ft = EXT2_FT_SYMLINK;
							else if (LINUX_S_ISCHR(tinode.i_mode)) ft = EXT2_FT_CHRDEV;
							else if (LINUX_S_ISBLK(tinode.i_mode)) ft = EXT2_FT_BLKDEV;
							else if (LINUX_S_ISFIFO(tinode.i_mode)) ft = EXT2_FT_FIFO;
							err = link_with_expand(fs, parent, base, target_ino, ft);
							if (!err) {
								tinode.i_links_count++;
								err = ext2fs_write_inode(fs, target_ino, &tinode);
							}
						}
					}
					if (!err && size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				}
				case '3': /* Char device */
					err = populate_special_node(fs, parent, base, LINUX_S_IFCHR, EXT2_FT_CHRDEV, perm, uid, gid, mtime, devmajor, devminor, &next_pax);
					if (!err && size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				case '4': /* Block device */
					err = populate_special_node(fs, parent, base, LINUX_S_IFBLK, EXT2_FT_BLKDEV, perm, uid, gid, mtime, devmajor, devminor, &next_pax);
					if (!err && size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				case '6': /* FIFO */
					err = populate_special_node(fs, parent, base, LINUX_S_IFIFO, EXT2_FT_FIFO, perm, uid, gid, mtime, 0, 0, &next_pax);
					if (!err && size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				default:
					/* Skip unsupported entry types cleanly. */
					if (size > 0 && skip_exact(stdin, size + pad) != 0) err = EIO;
					break;
				}
			}
		}

		if (err) {
			fprintf(stderr, "dqd-tar2ext4: entry \"%s\" (type %c): %s\n", norm_path, type, error_message(err));
			free(norm_path);
			break;
		}
		free(norm_path);
		pax_reset(&next_pax);
		free(gnu_longname);
		gnu_longname = NULL;
		free(gnu_longlink);
		gnu_longlink = NULL;
	}

	pax_reset(&next_pax);
	free(gnu_longname);
	free(gnu_longlink);
	free(io_buf);

	errcode_t cerr = ext2fs_close(fs);
	if (err) return 1;
	if (cerr) {
		fprintf(stderr, "dqd-tar2ext4: ext2fs_close: %s\n", error_message(cerr));
		return 1;
	}
	return 0;
}

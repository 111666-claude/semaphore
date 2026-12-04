// Path checks that mirror the server-side lexical validation
// (db.ValidateRepositoryRelativePath). The server is the authority — it rejects
// again at template save and against the real checkout before a task — these
// exist only to fail fast in the form.

// isRepositoryRelativePath reports whether value can name a file inside the
// repository checkout. It rejects absolute paths (POSIX and Windows drive
// paths), backslash escapes, and any ".." reaching outside the root.
export default function isRepositoryRelativePath(value) {
  if (!value || !value.trim()) {
    return false;
  }

  const normalize = (p) => p.replaceAll('\\', '/');

  // A colon means a Windows drive ("C:/...") or alternate data stream style.
  if (normalize(value).includes(':')) {
    return false;
  }

  // Both separator conventions are checked because the runner may be Windows.
  const variants = [value, normalize(value)];
  return variants.every((variant) => {
    if (variant.startsWith('/')) {
      return false;
    }

    const segments = variant.split('/').filter((s) => s !== '' && s !== '.');
    let depth = 0;
    return segments.every((segment) => {
      depth = segment === '..' ? depth - 1 : depth + 1;
      return depth >= 0;
    });
  });
}

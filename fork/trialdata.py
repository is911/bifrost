"""Throwaway data for a trial boot on the server (DOKPLOY.md). Prints counts and names, never values.

  trialdata.py prepare <live data dir> <trial data dir>
  trialdata.py compare <data dir before the boot> <data dir after it>

prepare copies config.db with SQLite's backup API and rebuilds logs.db empty from the live schema
plus its applied-migration list, so no request data is copied. compare reports what the boot removed.
"""

import os
import sqlite3
import sys


def read_only(path):
    return sqlite3.connect(f"file:{path}?mode=ro", uri=True, timeout=30)


def prepare(live, trial):
    os.makedirs(os.path.join(trial, "logs"), exist_ok=True)

    src = read_only(f"{live}/config.db")
    dst = sqlite3.connect(f"{trial}/config.db")
    src.backup(dst)
    print("config.db copy integrity:", dst.execute("PRAGMA integrity_check").fetchone()[0])
    src.close()
    dst.close()

    src = read_only(f"{live}/logs.db")
    dst = sqlite3.connect(f"{trial}/logs.db")
    objects = src.execute(
        "SELECT type, name, sql FROM sqlite_master WHERE sql IS NOT NULL AND name NOT LIKE 'sqlite_%' "
        "ORDER BY CASE type WHEN 'table' THEN 0 WHEN 'index' THEN 1 ELSE 2 END"
    ).fetchall()
    for _, _, sql in objects:
        dst.execute(sql)
    for table in [name for kind, name, _ in objects if kind == "table" and "migration" in name]:
        rows = src.execute(f'SELECT * FROM "{table}"').fetchall()
        if rows:
            marks = ",".join("?" * len(rows[0]))
            dst.executemany(f'INSERT INTO "{table}" VALUES ({marks})', rows)
        print(f"logs.db schema copied; {table}: {len(rows)} applied migrations")
    dst.commit()
    src.close()
    dst.close()


def shape(path):
    db = read_only(path)
    tables = [r[0] for r in db.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")]
    rows = {t: db.execute(f'SELECT COUNT(*) FROM "{t}"').fetchone()[0] for t in tables}
    columns = {t: {r[1] for r in db.execute(f'PRAGMA table_info("{t}")')} for t in tables}
    db.close()
    return rows, columns


def compare(before, after):
    for name in ("config.db", "logs.db"):
        old_rows, old_columns = shape(f"{before}/{name}")
        new_rows, new_columns = shape(f"{after}/{name}")
        print(f"{name}: tables {len(old_rows)} -> {len(new_rows)}, migrations {old_rows.get('migrations')} -> {new_rows.get('migrations')}")
        print("  tables removed:", sorted(set(old_rows) - set(new_rows)) or "none")
        print("  tables with fewer rows:", {t: (n, new_rows[t]) for t, n in old_rows.items() if t in new_rows and new_rows[t] < n} or "none")
        print("  columns removed:", {t: sorted(c - new_columns[t]) for t, c in old_columns.items() if t in new_columns and c - new_columns[t]} or "none")


if __name__ == "__main__":
    if len(sys.argv) != 4 or sys.argv[1] not in ("prepare", "compare"):
        sys.exit(__doc__)
    {"prepare": prepare, "compare": compare}[sys.argv[1]](sys.argv[2], sys.argv[3])

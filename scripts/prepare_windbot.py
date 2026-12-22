"""Prepare an isolated English database and scripts for IceYGO 8c432e4.

Run from the project root with the revisions listed in docs/windbot.md.
Only the staging directory is written. No executor or YDK is changed.
"""

import argparse
from pathlib import Path
import shutil
import sqlite3


# Same cards, matched by the Japanese title on the ProjectIgnis script and
# the released passcode in WindBot's Ashtra list. GetID() uses the filename.
PASSCODES = {
    101403009: 43596329,  # Fire Fiend of the White Crow Forest
    101403018: 31439641,  # Ashtrata Tamayori
    101403034: 63928793,  # Diabellze the Mistress of the White Crow Forest
    101403039: 21299968,  # Ashtrama Yoami
    101403059: 19954877,  # The Deep Forest of the White Crow
    101403078: 31321471,  # Illusion of the White Crow Witch
}


def prepare(babel, scripts, output):
    output.mkdir(parents=True, exist_ok=False)
    for config in ("replay_priors", "eval_weights", "search_config", "card_overrides"):
        shutil.copy(Path("data") / (config + ".json"), output)
    target = output / "scripts"
    target.mkdir()
    for path in scripts.glob("*.lua"):
        shutil.copyfile(path, target / path.name)
    shutil.copytree(scripts / "official", target / "official")
    database = output / "cards.cdb"
    shutil.copyfile(babel / "cards.cdb", database)
    with sqlite3.connect(database, uri=True) as db:
        for alias, name in [("release", "release-betb"), ("preview", "prerelease-imph")]:
            uri = (babel / (name + ".cdb")).resolve().as_uri() + "?mode=ro"
            db.execute(f"ATTACH DATABASE ? AS {alias}", (uri,))
        for table in ("datas", "texts"):
            db.execute(f"INSERT INTO main.{table} SELECT * FROM release.{table}")
            for old, new in PASSCODES.items():
                row = db.execute(f"SELECT * FROM preview.{table} WHERE id=?", (old,)).fetchone()
                if row is None:
                    raise ValueError(f"Missing {old} in prerelease-imph.cdb")
                fields = ",".join("?" for _ in row)
                db.execute(f"INSERT INTO main.{table} VALUES ({fields})", (new, *row[1:]))
        for old, new in PASSCODES.items():
            src = scripts / "pre-release" / f"c{old}.lua"
            shutil.copyfile(src, target / "official" / f"c{new}.lua")
        print(db.execute("SELECT COUNT(*) FROM datas").fetchone()[0], "cards in", database)
    db.close()


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--babel", type=Path, default=Path("third_party/wb-cdb"))
    parser.add_argument("--scripts", type=Path, default=Path("third_party/wb-scripts"))
    parser.add_argument("--out", type=Path, default=Path("bin/wb-data"))
    args = parser.parse_args()
    prepare(args.babel, args.scripts, args.out)

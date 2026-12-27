#!/usr/bin/env python3
"""
Phase 4 Offline PTIE GBDT Leaf Evaluator Trainer (LightGBM / scikit-learn -> Pure-Go JSON).

Reads JSONL rows exported by `arena.exe -export-dataset <path.jsonl>`, trains a compact
shallow gradient-boosted decision tree ensemble (64-96 trees, depth 5) with archetype-grouped
cross-validation against the PTIE target `y = 0.7 * outcome + 0.3 * sigmoid(V_oracle(t+2)/12)`,
compares out-of-fold Brier score & AUC against EDOPBot's 29-weight linear baseline, and exports
a zero-allocation flat-slice pure-Go model to `data/eval_gbdt.json`.
"""

import argparse
import datetime
import json
import math
import os
import sys
from collections import defaultdict

import numpy as np
from sklearn.metrics import brier_score_loss, roc_auc_score
from sklearn.model_selection import GroupKFold, KFold

NUM_FEATURES = 52


def load_dataset(paths):
    X_list, y_list, z_list, lin_list, groups = [], [], [], [], []
    for path in paths:
        with open(path, "r", encoding="utf-8") as fh:
            for line in fh:
                line = line.strip()
                if not line:
                    continue
                rec = json.loads(line)
                feats = rec.get("features")
                if not feats or len(feats) != NUM_FEATURES:
                    continue
                X_list.append(feats)
                y_list.append(float(rec["ptie_target"]))
                z_list.append(float(rec["outcome"]))
                lin_list.append(float(rec.get("linear_score", 0.0)))
                groups.append(str(rec.get("archetype", "unknown")))
    if not X_list:
        raise RuntimeError("No valid training rows loaded")
    return (
        np.asarray(X_list, dtype=np.float32),
        np.asarray(y_list, dtype=np.float64),
        np.asarray(z_list, dtype=np.float64),
        np.asarray(lin_list, dtype=np.float64),
        np.asarray(groups),
    )


def export_sklearn_tree(tree_estimator, lr):
    t = tree_estimator.tree_
    n = t.node_count
    feature_idx = []
    threshold = []
    left_child = []
    right_child = []
    leaf_val = []
    for i in range(n):
        if t.children_left[i] == -1:
            feature_idx.append(-1)
            threshold.append(0.0)
            left_child.append(0)
            right_child.append(0)
            leaf_val.append(round(float(t.value[i].ravel()[0] * lr), 6))
        else:
            feature_idx.append(int(t.feature[i]))
            threshold.append(round(float(t.threshold[i]), 6))
            left_child.append(int(t.children_left[i]))
            right_child.append(int(t.children_right[i]))
            leaf_val.append(0.0)
    return {
        "feature_idx": feature_idx,
        "threshold": threshold,
        "left_child": left_child,
        "right_child": right_child,
        "leaf_val": leaf_val,
    }


def export_lgbm_tree(tree_dict):
    feature_idx = []
    threshold = []
    left_child = []
    right_child = []
    leaf_val = []

    def dfs(node):
        idx = len(feature_idx)
        feature_idx.append(-1)
        threshold.append(0.0)
        left_child.append(0)
        right_child.append(0)
        leaf_val.append(0.0)
        if "split_feature" in node:
            feature_idx[idx] = int(node["split_feature"])
            threshold[idx] = round(float(node["threshold"]), 6)
            l = dfs(node["left_child"])
            r = dfs(node["right_child"])
            left_child[idx] = l
            right_child[idx] = r
        else:
            leaf_val[idx] = round(float(node["leaf_value"]), 6)
        return idx

    dfs(tree_dict["tree_structure"])
    return {
        "feature_idx": feature_idx,
        "threshold": threshold,
        "left_child": left_child,
        "right_child": right_child,
        "leaf_val": leaf_val,
    }


def train_and_predict_fold(X_tr, y_tr, X_va, args, use_lgbm):
    if use_lgbm:
        import lightgbm as lgb

        model = lgb.LGBMRegressor(
            objective="cross_entropy",
            n_estimators=args.n_estimators,
            max_depth=args.max_depth,
            num_leaves=args.num_leaves,
            min_child_samples=args.min_leaf,
            learning_rate=args.lr,
            subsample=0.8,
            subsample_freq=1,
            colsample_bytree=0.85,
            reg_lambda=2.0,
            random_state=args.seed,
            n_jobs=-1,
            verbose=-1,
        )
        model.fit(X_tr, y_tr)
        preds = np.clip(model.predict(X_va), 0.005, 0.995)
        return model, preds

    from sklearn.ensemble import GradientBoostingRegressor

    model = GradientBoostingRegressor(
        loss="squared_error",
        n_estimators=args.n_estimators,
        max_depth=args.max_depth,
        min_samples_leaf=args.min_leaf,
        learning_rate=args.lr,
        subsample=0.8,
        max_features=0.85,
        random_state=args.seed,
    )
    model.fit(X_tr, y_tr)
    preds = np.clip(model.predict(X_va), 0.005, 0.995)
    return model, preds


def main():
    ap = argparse.ArgumentParser(description="Train Phase 4 PTIE GBDT evaluator and export pure-Go JSON")
    ap.add_argument("--input", nargs="+", required=True, help="Input JSONL dataset file(s)")
    ap.add_argument("--output", default="data/eval_gbdt.json", help="Output pure-Go GBDT JSON path")
    ap.add_argument("--n-estimators", type=int, default=80)
    ap.add_argument("--max-depth", type=int, default=5)
    ap.add_argument("--num-leaves", type=int, default=24)
    ap.add_argument("--min-leaf", type=int, default=40)
    ap.add_argument("--lr", type=float, default=0.05)
    ap.add_argument("--score-scale", type=float, default=24.0)
    ap.add_argument("--seed", type=int, default=42)
    args = ap.parse_args()

    use_lgbm = False
    try:
        import lightgbm  # noqa: F401
        use_lgbm = True
    except ImportError:
        use_lgbm = False

    X, y, z, lin, groups = load_dataset(args.input)
    unique_groups = np.unique(groups)
    print(f"Loaded {len(X)} PTIE rows across {len(unique_groups)} archetype groups: {list(unique_groups)}")
    print(f"Trainer backend: {'lightgbm (cross_entropy)' if use_lgbm else 'sklearn GradientBoostingRegressor (Brier)'}")

    # Archetype-grouped cross-validation when >= 3 archetypes exist, else 5-fold CV.
    if len(unique_groups) >= 3:
        n_splits = min(5, len(unique_groups))
        splitter = GroupKFold(n_splits=n_splits).split(X, y, groups)
    else:
        n_splits = min(5, max(2, len(X) // 50))
        splitter = KFold(n_splits=n_splits, shuffle=True, random_state=args.seed).split(X, y)

    oof_preds = np.zeros(len(X), dtype=np.float64)
    for fold, (tr_idx, va_idx) in enumerate(splitter):
        _, fold_pred = train_and_predict_fold(X[tr_idx], y[tr_idx], X[va_idx], args, use_lgbm)
        oof_preds[va_idx] = fold_pred

    # Compare strictly on decisive real outcomes (z in {0, 1}).
    decisive = (z == 0.0) | (z == 1.0)
    z_dec = z[decisive]
    oof_dec = oof_preds[decisive]
    lin_prob = 1.0 / (1.0 + np.exp(-np.clip(lin[decisive] / 10.0, -20.0, 20.0)))

    gbdt_brier = float(brier_score_loss(z_dec, oof_dec))
    lin_brier = float(brier_score_loss(z_dec, lin_prob))
    gbdt_auc = float(roc_auc_score(z_dec, oof_dec)) if len(np.unique(z_dec)) == 2 else 0.5
    lin_auc = float(roc_auc_score(z_dec, lin_prob)) if len(np.unique(z_dec)) == 2 else 0.5
    print(f"Out-of-fold CV (decisive n={int(decisive.sum())}):")
    print(f"  Linear 29-feat baseline : Brier={lin_brier:.4f}  AUC={lin_auc:.4f}")
    print(f"  Phase 4 PTIE GBDT       : Brier={gbdt_brier:.4f}  AUC={gbdt_auc:.4f}")

    # Blend check (alpha=0.35 / 0.50).
    for alpha in (0.25, 0.35, 0.50, 0.75):
        blend_p = (1.0 - alpha) * lin_prob + alpha * oof_dec
        b_brier = float(brier_score_loss(z_dec, blend_p))
        b_auc = float(roc_auc_score(z_dec, blend_p)) if len(np.unique(z_dec)) == 2 else 0.5
        print(f"  Blend alpha={alpha:.2f}        : Brier={b_brier:.4f}  AUC={b_auc:.4f}")

    # Fit final ensemble on all training data.
    final_model, _ = train_and_predict_fold(X, y, X[:1], args, use_lgbm)

    if use_lgbm:
        dump = final_model.booster_.dump_model()
        trees = [export_lgbm_tree(ti) for ti in dump["tree_info"]]
        # LightGBM cross_entropy init score is log(mean(y)/(1-mean(y))) baked into tree 0 or objective.
        p0 = float(np.clip(np.mean(y), 1e-4, 1.0 - 1e-4))
        base_margin = math.log(p0 / (1.0 - p0))
        prob_space = False
        trainer_name = "lightgbm-ptie"
    else:
        base_margin = float(final_model.init_.constant_.ravel()[0])
        trees = [export_sklearn_tree(est[0], args.lr) for est in final_model.estimators_]
        prob_space = True
        trainer_name = "sklearn-gbdt-ptie"

    payload = {
        "version": 1,
        "generated_at": datetime.datetime.now(datetime.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"),
        "trainer": trainer_name,
        "num_features": NUM_FEATURES,
        "samples": int(len(X)),
        "base_margin": round(base_margin, 6),
        "score_scale": float(args.score_scale),
        "prob_space": prob_space,
        "cv_brier": round(gbdt_brier, 5),
        "cv_auc": round(gbdt_auc, 5),
        "trees": trees,
    }

    os.makedirs(os.path.dirname(os.path.abspath(args.output)), exist_ok=True)
    with open(args.output, "w", encoding="utf-8") as fh:
        json.dump(payload, fh, separators=(",", ":"))
    size_kb = os.path.getsize(args.output) / 1024.0
    print(f"Exported {len(trees)} trees to {args.output} ({size_kb:.1f} KB)")


if __name__ == "__main__":
    main()

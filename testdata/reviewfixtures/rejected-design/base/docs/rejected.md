# Rejected designs

- Package-level mutable caches. Lookups take a `*Resolver` that owns its cache; a global map made tests order-dependent and was removed.

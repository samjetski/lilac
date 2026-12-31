<!-- SPDX-License-Identifier: GPL-3.0-or-later -->

# YAML library behavior

## YAML library evaluation

`TestYAMLLibraryComparison` executes the same gateway scalar update using
`github.com/goccy/go-yaml` **v1.19.2** (`ParseComments` and `Path.ReplaceWithReader`)
and the bounded `go.yaml.in/yaml/v4` **v4.0.0-rc.6** node editor.

Observed on the checked-in fixture:

| Property | goccy path replacement | yaml/v4 bounded node edit |
| --- | --- | --- |
| Repeated public model names retained | yes | yes |
| Unknown native fields retained | yes | yes |
| Edited scalar's inline `manual price` comment retained | **no** | **yes** |
| Trailing gateway comment retained | yes | yes |
| Original formatting universally retained | no | no |

**Decision: use yaml/v4 nodes for supported editing.** Explicit node kinds,
anchors/aliases, tags, ordered children and comment fields make the conservative
safety checks and comment transfer direct. The production safety tests additionally
exercise duplicates, complex/merge keys, multi-document rejection, list
replacement, unknown fields, block strings, quoted values and anchor policies.
A bare yaml/v4 node round trip also changes bytes on this fixture; exact no-op
preservation comes from bypassing encoding, not from a lossless-emitter claim.

This comparison establishes the behavior of these pinned paths, not an assertion
that goccy cannot support a different custom editor. It would require additional
comment-transfer policy too. yaml/v4 is currently a release candidate; retain the
corpus when upgrading. goccy remains a test dependency for reproducible evidence.

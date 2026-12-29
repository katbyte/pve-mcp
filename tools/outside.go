package tools

// answerLength is the most of any one piece of text an answer carries: what came from the PVE is cleaned of what does not show and cut to this.
const answerLength = 16 << 10

// handles are the answer fields, by JSON name, that a later call hands back or a person types in: a guest's name, a node's, a task's id, a
// storage's. They go back exactly as they came, so the registry leaves them uncleaned.
var handles = []string{"name", "node", "upid", "storage", "volid", "id", "snapshot", "parent", "datastore", "namespace", "server", "pool", "user", "backup_id"}

// serverSaid are the answer fields that carry the PVE's own words for what is wrong or what happened. Such words can quote an address with a password
// in it, which was never the caller's to see, so an address under one of these names loses its sign-in, its query and what follows a #.
var serverSaid = []string{"status", "note", "lines", "detail"}

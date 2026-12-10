// Package secrets keeps the current values of credentials that can change while a process runs, so a rotated
// credential reaches the code that uses it without a restart.
//
// A process normally reads its credentials from its environment when it starts, and keeps those values until it
// stops. This package keeps them in a Store instead:
//
//   - A Source watches where the credentials live (for the server, the Kubernetes Secret its pods load their
//     environment from) and gives the Store each new version, all keys at once.
//   - Code that uses a credential calls Follow once, with the value it read from its environment, and then calls
//     Secret.Value at each use: the next request after a rotation carries the new value. Value is one atomic load and
//     one map lookup, with no lock and no allocation, so it can be called on every request.
//   - Store.Status, served by Handler, reports which version a process applied and, by fingerprint, which value of
//     each followed credential it uses. A tool that rotates a credential reads it from every pod to see the new value
//     arrive everywhere before it revokes the old one.
//
// Until a Source applies its first version (and on laptops and in tests, where nothing is watched), a followed
// Secret returns the value given to Follow. A key that later disappears from the Source, or becomes empty, keeps its
// last value: removing a credential takes a restart, so a mistaken edit cannot blank one in running processes.
//
// Values that must change together, such as a database user and its password, are read from one Snapshot with
// Secret.ValueIn, so a reader never pairs the new user with the old password.
package secrets

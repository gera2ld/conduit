// Set the version, commit, and tag the npm package and the Go module together.
// Nothing is pushed. Usage: just release <version>
import { $ } from "bun";

const version = process.argv[2];
if (!version) throw new Error("Usage: just release <version>");

const npmTag = `v${version}`;
const goTag = `packages/conduit-go/v${version}`;

if (await $`git status --porcelain`.text()) throw new Error("Commit your changes first");

await $`just ci spec-slow`;

await $`bun pm version ${version} --no-git-tag-version`.cwd("packages/conduit-ts");
await $`git commit -am ${`chore: release ${version}`}`;
await $`git tag ${npmTag}`;
await $`git tag ${goTag}`;

console.log(`
Tagged ${npmTag} and ${goTag}. To release:

1. git push origin ${npmTag}
2. Wait for ${version} to appear on npm
3. git push origin main ${goTag}`);

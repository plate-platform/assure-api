#!/usr/bin/env node
/**
 * AST-based Playwright test parser.
 *
 * Reads a Playwright test file from stdin and outputs a structured JSON AST
 * extraction that the Go backend consumes to build TestSteps, detect variables,
 * dynamic data patterns, and unresolved expressions.
 *
 * Usage:  echo '<script>' | node parse.js [--filename foo.spec.ts]
 *         node parse.js --file path/to/spec.ts
 */

const { parse } = require("@babel/parser");
const traverse = require("@babel/traverse").default;
const t = require("@babel/types");
const fs = require("fs");

// ---------------------------------------------------------------------------
// CLI
// ---------------------------------------------------------------------------
const args = process.argv.slice(2);
let filename = null;
let inputFile = null;

for (let i = 0; i < args.length; i++) {
  if (args[i] === "--filename" && args[i + 1]) filename = args[++i];
  else if (args[i] === "--file" && args[i + 1]) inputFile = args[++i];
}
// Derive filename from inputFile if not explicitly set
if (!filename && inputFile) {
  filename = require("path").basename(inputFile);
} else if (!filename) {
  filename = "unknown.spec.ts";
}

function main() {
  let code;
  if (inputFile) {
    code = fs.readFileSync(inputFile, "utf-8");
  } else {
    code = fs.readFileSync(0, "utf-8"); // stdin
  }
  const result = parsePlaywrightFile(code, filename);
  process.stdout.write(JSON.stringify(result, null, 2));
}

// ---------------------------------------------------------------------------
// Parse entry point
// ---------------------------------------------------------------------------
function parsePlaywrightFile(code, filename) {
  let ast;
  try {
    ast = parse(code, {
      sourceType: "module",
      plugins: ["typescript", "jsx", "decorators-legacy"],
      errorRecovery: true,
    });
  } catch (err) {
    return { error: `Parse error: ${err.message}`, filename };
  }

  const ctx = {
    filename,
    imports: [],
    constants: {},         // name -> { value, loc }
    envRefs: [],           // { name, expression, loc }
    templateVars: [],      // { name, expression, loc }
    testUseConfig: {},     // baseURL, extraHTTPHeaders, etc.
    describes: [],         // { name, loc, beforeEach, afterEach, tests }
    standaloneTests: [],   // tests outside describe
    beforeEachBlocks: [],  // file-level beforeEach
    afterEachBlocks: [],   // file-level afterEach
    apiCalls: [],          // { method, url, headers, body, loc }
    pageActions: [],       // { action, target, value, loc }
    dynamicPatterns: [],   // { type, expression, loc }
    unresolvedExpressions: [], // { expression, context, loc }
    helpers: {},           // function declarations
    fixtures: [],          // test.extend fixtures
    fixtureClassMap: [],   // { fixtureName, className, loc } from test.extend
    classDefs: {},         // className -> { methods: [{ name, params, async, steps }] }
    testAliases: new Set(),// variable names assigned from test.extend() (e.g., "myTest")
    runtimeVars: {},       // varName -> { capture_source, capture_method, has_producer, ... }
  };

  // First pass: collect top-level declarations and imports
  collectTopLevel(ast, ctx);

  // Pass 1.5: resolve imported literal arrays so for...of loops can expand them
  resolveImportedArrays(ctx);

  // Second pass: traverse for deep extraction
  deepTraverse(ast, ctx, code);

  // Third pass: extract steps from top-level helper function bodies.
  // Must run after deepTraverse so ctx.constants, ctx.fixtureClassMap, etc. are
  // fully populated — helper functions may reference file-level constants.
  extractHelperSteps(ctx, code);

  return buildOutput(ctx);
}

// ---------------------------------------------------------------------------
// Pass 3: Extract steps from top-level helper function bodies
// ---------------------------------------------------------------------------
// Runs after deepTraverse so constants/fixtureClassMap are populated.
// For each declared helper function, runs the same step-extraction logic used
// for test bodies and stores the resulting steps on ctx.helpers[name].steps.
// These steps are emitted in the helpers[] output array and consumed by the Go
// importer's BuildStandaloneHelperMap so it can inline helpers that call
// page.waitForFunction, localStorage assertions, etc. without a regex fallback.
function extractHelperSteps(ctx, code) {
  for (const [name, info] of Object.entries(ctx.helpers)) {
    if (!info.node || !t.isBlockStatement(info.node.body)) continue;
    const helperCtx = Object.assign({}, ctx, {
      localLocators: {},
      unresolvedExpressions: [], // don't pollute the file-level list
    });
    extractStepsFromFn(info.node, helperCtx, { steps: info.steps }, code);
  }
}

// ---------------------------------------------------------------------------
// Pass 1: Top-level collection
// ---------------------------------------------------------------------------
function collectTopLevel(ast, ctx) {
  for (const node of ast.program.body) {
    // Import declarations
    if (t.isImportDeclaration(node)) {
      ctx.imports.push({
        source: node.source.value,
        specifiers: node.specifiers.map((s) => ({
          local: s.local.name,
          imported: t.isImportSpecifier(s) ? (s.imported.name || s.imported.value) : null,
          type: s.type,
        })),
        loc: locOf(node),
      });
    }

    // Variable declarations: const/let/var
    if (t.isVariableDeclaration(node)) {
      for (const decl of node.declarations) {
        if (t.isIdentifier(decl.id) && decl.init) {
          const name = decl.id.name;
          const val = extractStaticValue(decl.init);
          ctx.constants[name] = { value: val, kind: node.kind, loc: locOf(node) };
        }
      }
    }

    // Function declarations — metadata only; steps are extracted in a later pass.
    if (t.isFunctionDeclaration(node) && node.id) {
      ctx.helpers[node.id.name] = {
        params: node.params.map(paramName),
        async: node.async,
        loc: locOf(node),
        node,        // kept for step-extraction pass; not emitted in output
        steps: [],
      };
    }

    // Class declarations — extract fields and methods with their step bodies
    if (t.isClassDeclaration(node) && node.id) {
      const className = node.id.name;
      const classFields = extractClassFields(node.body.body);
      const methods = extractClassMethods(node.body.body, ctx, classFields);
      const locatorFactories = extractLocatorFactories(node.body.body, classFields);
      ctx.classDefs[className] = { methods, fields: classFields, locatorFactories, loc: locOf(node) };
    }

    // Also handle: const ClassName = class { ... } or export default class { ... }
    if (t.isVariableDeclaration(node)) {
      for (const decl of node.declarations) {
        if (t.isIdentifier(decl.id) && decl.init && t.isClassExpression(decl.init)) {
          const className = decl.id.name;
          const classFields = extractClassFields(decl.init.body.body);
          const methods = extractClassMethods(decl.init.body.body, ctx, classFields);
          const locatorFactories = extractLocatorFactories(decl.init.body.body, classFields);
          ctx.classDefs[className] = { methods, fields: classFields, locatorFactories, loc: locOf(node) };
        }
      }
    }

    // Export declarations may wrap class declarations
    if (t.isExportNamedDeclaration(node) && node.declaration) {
      if (t.isClassDeclaration(node.declaration) && node.declaration.id) {
        const className = node.declaration.id.name;
        const classFields = extractClassFields(node.declaration.body.body);
        const methods = extractClassMethods(node.declaration.body.body, ctx, classFields);
        const locatorFactories = extractLocatorFactories(node.declaration.body.body, classFields);
        ctx.classDefs[className] = { methods, fields: classFields, locatorFactories, loc: locOf(node) };
      }
    }
  }
}

// ---------------------------------------------------------------------------
// Pass 1.5: Resolve imported literal arrays
// ---------------------------------------------------------------------------

// Injects exported literal values from relative imports into ctx.constants so
// resolveValue() and for...of expansion see the actual data instead of missing
// the identifier entirely.  Cycle-safe via the `visiting` Set.
function resolveImportedArrays(ctx) {
  if (!inputFile) return; // stdin mode: no base path to resolve against
  const nodePath = require("path");
  const baseDir = nodePath.dirname(inputFile);
  const moduleCache = {}; // absPath → exports map (null = parse failed/not found)
  const visiting  = new Set(); // cycle guard

  for (const imp of ctx.imports) {
    const src = imp.source;
    if (!src.startsWith("./") && !src.startsWith("../")) continue; // skip npm imports

    const resolved = resolveModulePath(baseDir, src);
    if (!resolved) continue;

    if (!(resolved in moduleCache)) {
      moduleCache[resolved] = parseModuleExports(resolved, visiting);
    }
    const exports = moduleCache[resolved];
    if (!exports) continue;

    for (const spec of imp.specifiers) {
      if (!spec.imported) continue; // skip default/namespace imports
      const localName    = spec.local;
      const exportedName = spec.imported;
      if (exportedName in exports) {
        // Local declarations (kind !== 'imported') always win over injected imports
        const existing = ctx.constants[localName];
        if (!existing || existing.kind === 'imported') {
          ctx.constants[localName] = {
            value:      exports[exportedName],
            kind:       'imported',
            sourceFile: resolved,
          };
        }
      }
    }
  }
}

// Resolve a module specifier (e.g. './test-data') to an absolute file path.
// Tries bare path, then common extensions, then /index.* variants.
function resolveModulePath(baseDir, src) {
  const nodePath = require("path");
  const base = nodePath.resolve(baseDir, src);
  const candidates = [
    base,
    base + '.ts', base + '.js', base + '.tsx', base + '.mjs', base + '.cjs',
    nodePath.join(base, 'index.ts'),
    nodePath.join(base, 'index.js'),
    nodePath.join(base, 'index.tsx'),
  ];
  for (const c of candidates) {
    try { fs.accessSync(c); return c; } catch (_) {}
  }
  return null;
}

// Parse a module file and return a map of exported strictly-literal values.
// Only accepts string/number/boolean scalars and homogeneous literal arrays.
function parseModuleExports(filePath, visiting) {
  if (visiting.has(filePath)) return null; // cycle guard
  visiting.add(filePath);

  let code;
  try { code = fs.readFileSync(filePath, 'utf-8'); } catch (_) {
    visiting.delete(filePath);
    return null;
  }

  let ast;
  try {
    ast = parse(code, {
      sourceType: 'module',
      plugins: ['typescript', 'jsx', 'decorators-legacy'],
      errorRecovery: true,
    });
  } catch (_) {
    visiting.delete(filePath);
    return null;
  }

  const exports = {};
  for (const node of ast.program.body) {
    if (!t.isExportNamedDeclaration(node) || !node.declaration) continue;
    if (!t.isVariableDeclaration(node.declaration)) continue;
    for (const decl of node.declaration.declarations) {
      if (!t.isIdentifier(decl.id) || !decl.init) continue;
      const val = extractStaticValue(decl.init);
      if (isStrictLiteral(val)) {
        exports[decl.id.name] = val;
      }
    }
  }

  visiting.delete(filePath);
  return exports;
}

// isStrictLiteral: accepts string/number/boolean scalars, or arrays where every
// element is one of those three primitives.  Rejects nulls, objects, nesting.
function isStrictLiteral(val) {
  if (val === null || val === undefined) return false;
  const typ = typeof val;
  if (typ === 'string' || typ === 'number' || typ === 'boolean') return true;
  if (Array.isArray(val)) {
    return val.length > 0 &&
      val.every(v => v !== null && v !== undefined &&
                     (typeof v === 'string' || typeof v === 'number' || typeof v === 'boolean'));
  }
  return false;
}

// ---------------------------------------------------------------------------
// Extract class locator fields from multiple POM patterns:
//   1. Class property fields:      readonly el = this.page.getByTestId("x")
//   2. Getter-based locators:      get el() { return this.page.getByTestId("x") }
//   3. Constructor assignments:    constructor(page) { this.el = page.getByTestId("x") }
//   4. Chained field refs:         readonly child = this.parent.getByTestId("y")
// Returns: { fieldName: { selector, selectorType } }
// ---------------------------------------------------------------------------
function extractClassFields(classBodyMembers) {
  const fields = {};

  // Collect raw locator chains from every source before resolving
  const rawChains = []; // { key, object, calls }

  // --- Source 1: Class property fields ---
  for (const member of classBodyMembers) {
    if (!t.isClassProperty(member) && !t.isClassPrivateProperty(member)) continue;
    const key = t.isIdentifier(member.key) ? member.key.name : null;
    if (!key || !member.value) continue;
    const chain = flattenMemberChainExpr(member.value);
    if (chain) rawChains.push({ key, object: chain.object, calls: chain.calls });
  }

  // --- Source 2: Getter methods ---
  for (const member of classBodyMembers) {
    if (!t.isClassMethod(member) || member.kind !== "get") continue;
    const key = t.isIdentifier(member.key) ? member.key.name : null;
    if (!key) continue;
    if (!t.isBlockStatement(member.body)) continue;
    const returnStmt = member.body.body.find(s => t.isReturnStatement(s));
    if (!returnStmt || !returnStmt.argument) continue;
    const chain = flattenMemberChainExpr(returnStmt.argument);
    if (chain) rawChains.push({ key, object: chain.object, calls: chain.calls });
  }

  // --- Source 3: Constructor assignments ---
  for (const member of classBodyMembers) {
    if (!t.isClassMethod(member) || member.kind !== "constructor") continue;
    if (!t.isBlockStatement(member.body)) continue;
    for (const stmt of member.body.body) {
      if (!t.isExpressionStatement(stmt)) continue;
      const expr = stmt.expression;
      if (!t.isAssignmentExpression(expr) || expr.operator !== "=") continue;
      if (!t.isMemberExpression(expr.left) || !t.isThisExpression(expr.left.object)) continue;
      const key = expr.left.property.name || expr.left.property.value;
      if (!key || key === "page") continue;
      const chain = flattenMemberChainExpr(expr.right);
      if (chain) rawChains.push({ key, object: chain.object, calls: chain.calls });
    }
  }

  // --- Resolution pass 1: chains rooted at page / this.page ---
  for (const { key, object, calls } of rawChains) {
    if (object !== "page" && object !== "this.page") continue;
    const sel = resolveLocatorChain(calls);
    if (sel) fields[key] = sel;
  }

  // --- Resolution pass 2: iteratively resolve field-to-field chains ---
  let changed = true;
  let maxPasses = 5;
  while (changed && maxPasses-- > 0) {
    changed = false;
    for (const { key, object, calls } of rawChains) {
      if (fields[key]) continue;
      if (!object.startsWith("this.")) continue;
      const parentField = object.slice(5);
      if (!fields[parentField]) continue;
      const sel = resolveLocatorChain(calls);
      if (sel) { fields[key] = sel; changed = true; }
    }
  }

  return fields;
}

// Resolve the last locator method in a call chain to { selector, selectorType }
function resolveLocatorChain(calls) {
  let selector = null;
  let selectorType = null;
  for (const { method, args: methodArgs } of calls) {
    if (LOCATOR_METHODS.has(method)) {
      const loc = resolveLocator(method, methodArgs, {});
      if (loc.nthFilter) {
        const composed = composeNthSelector(selector, selectorType, loc.nthFilter, loc.nthArg);
        if (composed) { selector = composed; selectorType = "css"; }
      } else if (loc.selector) {
        selector = composeDescendantSelector(selector, loc.selector);
        selectorType = "css";
      }
    }
  }
  if (!selector) return null;
  return { selector, selectorType: selectorType || "css" };
}

// Like flattenMemberChain but works on any expression (not just CallExpression root)
function flattenMemberChainExpr(expr) {
  // If it's a call expression, use the standard logic
  if (t.isCallExpression(expr)) {
    const calls = [];
    let current = expr;
    while (t.isCallExpression(current)) {
      const callee = current.callee;
      if (!t.isMemberExpression(callee)) break;
      const method = callee.property.name || callee.property.value;
      calls.unshift({ method, args: current.arguments });
      current = callee.object;
    }
    const object = memberToString(current);
    if (!object) return null;
    return { object, calls };
  }
  return null;
}

// ---------------------------------------------------------------------------
// Extract class methods with class field + locator factory awareness
// ---------------------------------------------------------------------------
function extractClassMethods(classBodyMembers, ctx, classFields) {
  // Build locator factory map from small "return locator" methods
  const locatorFactories = extractLocatorFactories(classBodyMembers, classFields);

  const methods = [];
  for (const member of classBodyMembers) {
    if (t.isClassMethod(member) && member.kind === "method" && t.isIdentifier(member.key)) {
      const methodSteps = [];
      // Context overlay with classFields + locatorFactories
      const methodCtx = Object.create(ctx);
      methodCtx.classFields = classFields;
      methodCtx.locatorFactories = locatorFactories;
      if (t.isBlockStatement(member.body)) {
        for (const stmt of member.body.body) {
          extractStepsFromStatement(stmt, methodCtx, { steps: methodSteps }, "");
        }
      }
      methods.push({
        name: member.key.name,
        params: member.params.map(paramName),
        async: member.async,
        steps: methodSteps,
        loc: locOf(member),
      });
    }
  }

  // Second pass: resolve this.methodName() internal calls by inlining sibling
  // method steps, with cycle detection and depth limit.
  const methodMap = {};
  for (const m of methods) methodMap[m.name] = m.steps;

  for (const m of methods) {
    m.steps = resolveInternalCalls(m.steps, methodMap, new Set([m.name]), 0);
  }

  return methods;
}

// ---------------------------------------------------------------------------
// Detect simple "locator factory" methods that return a page locator
// e.g.  getInput(name) { return this.page.getByTestId(name) }
// Returns: { methodName: { locatorMethod, paramIndex } }
// ---------------------------------------------------------------------------
function extractLocatorFactories(classBodyMembers, classFields) {
  const factories = {};
  for (const member of classBodyMembers) {
    if (!t.isClassMethod(member) || member.kind !== "method") continue;
    const key = t.isIdentifier(member.key) ? member.key.name : null;
    if (!key || !t.isBlockStatement(member.body)) continue;

    // Must be a single-return method (ignoring empty statements)
    const stmts = member.body.body.filter(s => !t.isEmptyStatement(s));
    if (stmts.length !== 1 || !t.isReturnStatement(stmts[0]) || !stmts[0].argument) continue;

    const chain = flattenMemberChainExpr(stmts[0].argument);
    if (!chain) continue;
    const { object, calls } = chain;
    // Must be rooted at page/this.page or a known field
    if (object !== "page" && object !== "this.page" &&
        !(object.startsWith("this.") && classFields[object.slice(5)])) continue;

    const params = member.params.map(paramName);
    for (const { method: locMethod, args: locArgs } of calls) {
      if (LOCATOR_METHODS.has(locMethod) && locArgs.length > 0) {
        // Case 1: first arg is a parameter → getByTestId(name), locator(sel)
        const argNode = locArgs[0];
        if (t.isIdentifier(argNode) && params.includes(argNode.name)) {
          factories[key] = {
            locatorMethod: locMethod,
            paramIndex: params.indexOf(argNode.name),
          };
          break;
        }
        // Case 2: getByRole('role', { name: param }) → role is literal, name is param
        if (locMethod === "getByRole" && locArgs.length >= 2 &&
            t.isStringLiteral(locArgs[0]) && t.isObjectExpression(locArgs[1])) {
          const nameProp = locArgs[1].properties.find(
            p => t.isObjectProperty(p) && propKeyName(p) === "name"
          );
          if (nameProp && t.isIdentifier(nameProp.value) && params.includes(nameProp.value.name)) {
            factories[key] = {
              locatorMethod: locMethod,
              paramIndex: params.indexOf(nameProp.value.name),
              roleArg: locArgs[0], // preserve the literal role arg
            };
            break;
          }
        }
      }
    }
  }
  return factories;
}

// Replace internal_method_call steps with the actual steps from the referenced
// method. Uses a visited set for cycle protection and a depth limit.
function resolveInternalCalls(steps, methodMap, visited, depth) {
  const MAX_DEPTH = 10;
  if (depth >= MAX_DEPTH) return steps;

  const resolved = [];
  for (const step of steps) {
    if (step.type === "internal_method_call" && methodMap[step.action] && !visited.has(step.action)) {
      const inlined = methodMap[step.action];
      const nextVisited = new Set(visited);
      nextVisited.add(step.action);
      const deepResolved = resolveInternalCalls(inlined, methodMap, nextVisited, depth + 1);
      resolved.push(...deepResolved);
    } else {
      resolved.push(step);
    }
  }
  return resolved;
}

// ---------------------------------------------------------------------------
// Pass 2: Deep AST traversal
// ---------------------------------------------------------------------------
function deepTraverse(ast, ctx, code) {
  // Track the current describe and test context
  const describeStack = [];
  let currentTestInfo = null;

  traverse(ast, {
    // ---- process.env.* references ----
    MemberExpression(path) {
      const expr = memberToString(path.node);
      if (expr && expr.startsWith("process.env.")) {
        const envName = expr.slice("process.env.".length);
        ctx.envRefs.push({ name: envName, expression: expr, loc: locOf(path.node) });
      }
    },

    // ---- Template literals with ${} ----
    TemplateLiteral(path) {
      for (const expr of path.node.expressions) {
        const src = memberToString(expr) || (t.isIdentifier(expr) ? expr.name : null);
        if (src) {
          ctx.templateVars.push({
            name: src.startsWith("process.env.") ? src.slice(12) : src,
            expression: `\${${src}}`,
            loc: locOf(path.node),
          });
        }
      }
    },

    // ---- Call expressions: test(), describe(), beforeEach(), page.*, request.* ----
    CallExpression(path) {
      const callee = path.node.callee;
      const args_ = path.node.arguments;

      // test.use({ ... })
      if (isMemberCall(callee, "test", "use") && args_.length > 0) {
        extractTestUseConfig(args_[0], ctx);
        return;
      }

      // test.extend<...>({ ... })
      if (isMemberCall(callee, "test", "extend") && args_.length > 0) {
        extractFixtures(args_[0], ctx);
        // Track the variable name assigned from test.extend() so we recognize it as a test call
        const parent = path.parentPath;
        if (parent && t.isVariableDeclarator(parent.node) && t.isIdentifier(parent.node.id)) {
          ctx.testAliases.add(parent.node.id.name);
        }
        return;
      }

      // test.describe('name', fn) — also recognizes aliases from test.extend()
      if ((isMemberCall(callee, "test", "describe") || isAliasDescribe(callee, ctx.testAliases)) && args_.length >= 2) {
        const name = staticStringArg(args_[0]);
        if (name) {
          const desc = { name, loc: locOf(path.node), beforeEach: [], afterEach: [], tests: [] };
          describeStack.push(desc);
          ctx.describes.push(desc);

          // Collect constants declared in the describe scope (e.g. const productApiUrl = "...")
          // so that route variables and other references resolve to actual values.
          const describeFn = args_[args_.length - 1];
          if ((t.isArrowFunctionExpression(describeFn) || t.isFunctionExpression(describeFn)) && t.isBlockStatement(describeFn.body)) {
            for (const stmt of describeFn.body.body) {
              if (t.isVariableDeclaration(stmt)) {
                for (const decl of stmt.declarations) {
                  if (t.isIdentifier(decl.id) && decl.init) {
                    const val = extractStaticValue(decl.init);
                    if (val !== null && val !== undefined) {
                      ctx.constants[decl.id.name] = { value: val, kind: stmt.kind, loc: locOf(stmt) };
                    }
                  }
                }
              }
            }
          }

          path.traverse({
            CallExpression(inner) {
              handleInsideDescribe(inner, desc, ctx, code);
            },
          });
          describeStack.pop();
          path.skip();
          return;
        }
      }

      // test.each(data)('name', fn) — parameterized test
      // Detected before isTestCall because callee is a CallExpression, not an Identifier.
      const eachInfo = tryExtractTestEach(callee, args_, ctx);
      if (eachInfo && args_.length >= 2) {
        const name = staticStringArg(args_[0]);
        if (name) {
          const fnNode = args_[args_.length - 1];
          if (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode)) {
            // Inject first-row values so resolveValue() returns real values instead of {{param}}.
            const injected = injectTestEachParamsIntoCtx(fnNode, eachInfo.firstRow, ctx);
            const steps = [];
            const testCtx = { steps };
            currentTestInfo = testCtx;
            extractStepsFromFn(fnNode, ctx, testCtx, code);
            currentTestInfo = null;
            // Clean up injected constants so they don't bleed into other tests.
            for (const k of Object.keys(injected)) delete ctx.constants[k];
            const rowLabel = eachInfo.rowCount > 1
              ? ` [first of ${eachInfo.rowCount} data rows]`
              : " [1 data row]";
            ctx.standaloneTests.push({
              name: name + rowLabel,
              steps,
              loc: locOf(path.node),
              testEach: { rowCount: eachInfo.rowCount, firstRow: eachInfo.firstRow, injected },
            });
          }
          path.skip();
          return;
        }
      }

      // Standalone test() / it()
      if (isTestCall(callee, ctx.testAliases) && args_.length >= 2) {
        const name = staticStringArg(args_[0]);
        if (name) {
          const steps = [];
          const testCtx = { steps };
          currentTestInfo = testCtx;
          const fnNode = args_[args_.length - 1];
          if (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode)) {
            extractStepsFromFn(fnNode, ctx, testCtx, code);
          }
          ctx.standaloneTests.push({ name, steps, loc: locOf(path.node) });
          currentTestInfo = null;
          path.skip();
          return;
        }
      }

      // File-level beforeEach / afterEach
      if (isHookCall(callee, "beforeEach")) {
        const fnNode = args_[args_.length - 1];
        if (fnNode && (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode))) {
          const steps = [];
          extractStepsFromFn(fnNode, ctx, { steps }, code);
          ctx.beforeEachBlocks.push({ steps, loc: locOf(path.node) });
        }
        path.skip();
        return;
      }

      if (isHookCall(callee, "afterEach")) {
        const fnNode = args_[args_.length - 1];
        if (fnNode && (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode))) {
          const steps = [];
          extractStepsFromFn(fnNode, ctx, { steps }, code);
          ctx.afterEachBlocks.push({ steps, loc: locOf(path.node) });
        }
        path.skip();
        return;
      }

      // Dynamic data patterns
      detectDynamicPattern(path, ctx);
    },
  });
}

// ---------------------------------------------------------------------------
// Inside-describe handler
// ---------------------------------------------------------------------------
function handleInsideDescribe(path, desc, ctx, code) {
  const callee = path.node.callee;
  const args_ = path.node.arguments;

  // test.each(data)('name', fn) inside describe — parameterized test
  const eachInfoD = tryExtractTestEach(callee, args_, ctx);
  if (eachInfoD && args_.length >= 2) {
    const name = staticStringArg(args_[0]);
    if (name) {
      const fnNode = args_[args_.length - 1];
      if (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode)) {
        const injected = injectTestEachParamsIntoCtx(fnNode, eachInfoD.firstRow, ctx);
        const steps = [];
        extractStepsFromFn(fnNode, ctx, { steps }, code);
        for (const k of Object.keys(injected)) delete ctx.constants[k];
        const rowLabel = eachInfoD.rowCount > 1
          ? ` [first of ${eachInfoD.rowCount} data rows]`
          : " [1 data row]";
        desc.tests.push({
          name: name + rowLabel,
          steps,
          loc: locOf(path.node),
          testEach: { rowCount: eachInfoD.rowCount, firstRow: eachInfoD.firstRow, injected },
        });
      }
      path.skip();
      return;
    }
  }

  // test() / it() inside describe
  if (isTestCall(callee, ctx.testAliases) && args_.length >= 2) {
    const name = staticStringArg(args_[0]);
    if (name) {
      const steps = [];
      const fnNode = args_[args_.length - 1];
      if (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode)) {
        extractStepsFromFn(fnNode, ctx, { steps }, code);
      }
      desc.tests.push({ name, steps, loc: locOf(path.node) });
      path.skip();
      return;
    }
  }

  // beforeEach inside describe
  if (isHookCall(callee, "beforeEach")) {
    const fnNode = args_[args_.length - 1];
    if (fnNode && (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode))) {
      const steps = [];
      extractStepsFromFn(fnNode, ctx, { steps }, code);
      desc.beforeEach.push({ steps, loc: locOf(path.node) });
    }
    path.skip();
    return;
  }

  // afterEach inside describe
  if (isHookCall(callee, "afterEach")) {
    const fnNode = args_[args_.length - 1];
    if (fnNode && (t.isArrowFunctionExpression(fnNode) || t.isFunctionExpression(fnNode))) {
      const steps = [];
      extractStepsFromFn(fnNode, ctx, { steps }, code);
      desc.afterEach.push({ steps, loc: locOf(path.node) });
    }
    path.skip();
    return;
  }
}

// ---------------------------------------------------------------------------
// Step extraction from function bodies
// ---------------------------------------------------------------------------
function extractStepsFromFn(fnNode, ctx, testCtx, code) {
  const body = t.isBlockStatement(fnNode.body) ? fnNode.body : null;
  if (!body) return;

  // Seed instanceClasses from fixture parameters.
  // Playwright tests use: test('...', async ({ homePage, checkoutPage }) => { ... })
  // The destructured params are fixture instances whose className is in fixtureClassMap.
  // Without this, resolvePOMRoot can't resolve chains like homePage.addToCart.click().
  if (fnNode.params && ctx.fixtureClassMap && ctx.fixtureClassMap.length > 0) {
    const fixtureMap = {};
    for (const { fixtureName, className } of ctx.fixtureClassMap) {
      fixtureMap[fixtureName] = className;
    }
    for (const param of fnNode.params) {
      // Handle destructured first param: async ({ page, homePage, checkoutPage }) => {}
      if (t.isObjectPattern(param)) {
        for (const prop of param.properties) {
          const localName = t.isObjectProperty(prop)
            ? (t.isIdentifier(prop.value) ? prop.value.name : null)
            : (t.isRestElement(prop) ? null : null);
          const keyName = t.isObjectProperty(prop) && t.isIdentifier(prop.key)
            ? prop.key.name
            : null;
          const name = localName || keyName;
          if (name && fixtureMap[name]) {
            if (!ctx.instanceClasses) ctx.instanceClasses = {};
            ctx.instanceClasses[name] = fixtureMap[name];
          }
        }
      }
    }
  }

  for (const stmt of body.body) {
    extractStepsFromStatement(stmt, ctx, testCtx, code);
  }
}

function extractStepsFromStatement(stmt, ctx, testCtx, code) {
  // Expression statements: page.goto(), page.click(), request.post(), expect()
  if (t.isExpressionStatement(stmt)) {
    const expr = stmt.expression;
    // Handle await
    const inner = t.isAwaitExpression(expr) ? expr.argument : expr;

    if (t.isCallExpression(inner)) {
      // expect(async () => { ... }).toPass() should expand the callback body
      // into concrete test steps, otherwise entire login/checkout flows collapse
      // into a single opaque assertion step.
      if (extractToPassSteps(inner, ctx, testCtx, code)) {
        return;
      }

      const step = matchCallToStep(inner, ctx, code);
      if (step) {
        step.loc = locOf(stmt);
        testCtx.steps.push(step);
        return;
      }
    }
  }

  // Variable declarations: const resp = await request.post(...)
  if (t.isVariableDeclaration(stmt)) {
    for (const decl of stmt.declarations) {
      // Track page-object instances to resolve chains like homePage.addToCart.click()
      if (t.isIdentifier(decl.id) && t.isNewExpression(decl.init) && t.isIdentifier(decl.init.callee)) {
        if (!ctx.instanceClasses) ctx.instanceClasses = {};
        ctx.instanceClasses[decl.id.name] = decl.init.callee.name;
      }

      // Track local locator variables: const activeLink = page.getByRole(...)
      // Store resolved selector so that later `activeLink.click()` resolves correctly
      // instead of being misclassified as a helper call.
      if (t.isIdentifier(decl.id) && decl.init) {
        const rawInit = t.isAwaitExpression(decl.init) ? decl.init.argument : decl.init;
        if (t.isCallExpression(rawInit)) {
          const locInfo = tryExtractPureLocator(rawInit, ctx);
          if (locInfo) {
            if (!ctx.localLocators) ctx.localLocators = {};
            ctx.localLocators[decl.id.name] = locInfo;
            // No step is emitted — this is only a variable assignment.
            // Skip the matchCallToStep block below to prevent double-processing.
            continue;
          }
        }
      }

      if (decl.init) {
        const inner = t.isAwaitExpression(decl.init) ? decl.init.argument : decl.init;

        // ── UI capture: const x = await locator.textContent() / inputValue() / getAttribute() ──
        if (t.isIdentifier(decl.id) && t.isCallExpression(inner)) {
          const captureStep = matchUICaptureStep(inner, decl.id.name, ctx);
          if (captureStep) {
            captureStep.loc = locOf(stmt);
            testCtx.steps.push(captureStep);
            ctx.runtimeVars[decl.id.name] = captureStep.metadata;
            detectDynamicInExpr(decl.init, ctx);
            continue;
          }
        }

        // ── API extraction: const x = (await response.json()).field  OR  await response.json() ──
        if (t.isIdentifier(decl.id)) {
          const extractStep = tryMatchJSONExtract(decl.init, decl.id.name, ctx);
          if (extractStep) {
            extractStep.loc = locOf(stmt);
            testCtx.steps.push(extractStep);
            ctx.runtimeVars[decl.id.name] = extractStep.metadata;
            detectDynamicInExpr(decl.init, ctx);
            continue;
          }
        }

        if (t.isCallExpression(inner)) {
          const step = matchCallToStep(inner, ctx, code);
          if (step) {
            step.loc = locOf(stmt);
            if (t.isIdentifier(decl.id)) {
              step.resultVar = decl.id.name;
              // Track API response variables so downstream JSON extraction can reference them
              if (step.type === 'api') {
                ctx.runtimeVars[decl.id.name] = {
                  runtime_var: decl.id.name,
                  capture_source: 'api_response',
                  capture_method: step.action || 'api',
                  has_producer: true,
                };
              }
            }
            testCtx.steps.push(step);
          }
        }
        // Detect dynamic patterns in variable initializers
        detectDynamicInExpr(decl.init, ctx);
      }
    }
  }

  // For loops, if blocks — recurse
  if (t.isForStatement(stmt) || t.isForInStatement(stmt)) {
    if (t.isBlockStatement(stmt.body)) {
      for (const s of stmt.body.body) extractStepsFromStatement(s, ctx, testCtx, code);
    }
  }
  if (t.isForOfStatement(stmt)) {
    unrollForOfLoop(stmt, ctx, testCtx, code);
  }
  if (t.isIfStatement(stmt)) {
    if (t.isBlockStatement(stmt.consequent)) {
      for (const s of stmt.consequent.body) extractStepsFromStatement(s, ctx, testCtx, code);
    }
    if (stmt.alternate && t.isBlockStatement(stmt.alternate)) {
      for (const s of stmt.alternate.body) extractStepsFromStatement(s, ctx, testCtx, code);
    }
  }
}

// Expand a for...of loop by binding each element of a known literal array into
// ctx.constants so steps get real values instead of {{loopVar}}.
// If the iterable cannot be statically resolved, emits a warning and returns
// early — do NOT recurse, which would produce {{loopVar}} placeholder steps.
function unrollForOfLoop(stmt, ctx, testCtx, code) {
  if (!t.isBlockStatement(stmt.body)) return;

  // Extract loop variable name: const item / let item / bare identifier
  let loopVarName = null;
  if (t.isVariableDeclaration(stmt.left) && stmt.left.declarations.length === 1) {
    const decl = stmt.left.declarations[0];
    if (t.isIdentifier(decl.id)) loopVarName = decl.id.name;
  } else if (t.isIdentifier(stmt.left)) {
    loopVarName = stmt.left.name;
  }

  // Resolve the iterable to a concrete array of values
  let arrayValues = null;
  const iterableName = t.isIdentifier(stmt.right) ? stmt.right.name : null;

  if (iterableName) {
    const c = ctx.constants[iterableName];
    if (c && Array.isArray(c.value) && c.value.length > 0) {
      arrayValues = c.value;
    }
  } else if (t.isArrayExpression(stmt.right)) {
    // Inline literal: for (const x of ['a', 'b', 'c'])
    const vals = stmt.right.elements.map(el => extractStaticValue(el));
    if (vals.length > 0 && vals.every(v => v !== null && v !== undefined)) {
      arrayValues = vals;
    }
  } else if (t.isCallExpression(stmt.right)) {
    // Handle array method calls on known arrays: array.slice(n, m), array.filter(), etc.
    // Only slice() is supported for static resolution since it takes numeric args.
    const callee = stmt.right.callee;
    if (t.isMemberExpression(callee) && t.isIdentifier(callee.object) &&
        t.isIdentifier(callee.property) && callee.property.name === 'slice') {
      const baseConst = ctx.constants[callee.object.name];
      if (baseConst && Array.isArray(baseConst.value) && baseConst.value.length > 0) {
        const sliceArgs = stmt.right.arguments.map(a => extractStaticValue(a));
        const start = typeof sliceArgs[0] === 'number' ? sliceArgs[0] : 0;
        const end   = typeof sliceArgs[1] === 'number' ? sliceArgs[1] : undefined;
        const sliced = baseConst.value.slice(start, end);
        if (sliced.length > 0) arrayValues = sliced;
      }
    }
  }

  if (!loopVarName || !arrayValues) {
    // Unresolvable — record a warning and skip the loop body entirely.
    // Build a readable description of the iterable for the warning.
    let iterableExpr = '[complex]';
    if (iterableName) {
      iterableExpr = iterableName;
    } else if (t.isCallExpression(stmt.right)) {
      const callee = stmt.right.callee;
      if (t.isMemberExpression(callee) && t.isIdentifier(callee.object) && t.isIdentifier(callee.property)) {
        iterableExpr = `${callee.object.name}.${callee.property.name}(...)`;
      }
    }
    ctx.unresolvedExpressions.push({
      expression: `for (const ${loopVarName || '?'} of ${iterableExpr})`,
      context:    'for-of-unresolved',
      loc:        stmt.loc ? `${stmt.loc.start.line}:${stmt.loc.start.column}` : '?',
      reason:     `iterable "${iterableExpr}" could not be statically resolved to a literal array`,
    });
    return; // no steps emitted from this loop
  }

  // Expand: one pass per element, with loop variable bound in ctx.constants.
  // Store original value (no forced string coercion — resolveValue handles stringify).
  for (const element of arrayValues) {
    const prev = ctx.constants[loopVarName];
    ctx.constants[loopVarName] = { value: element, kind: 'for-of' };
    for (const s of stmt.body.body) extractStepsFromStatement(s, ctx, testCtx, code);
    if (prev !== undefined) ctx.constants[loopVarName] = prev;
    else delete ctx.constants[loopVarName];
  }
}

// Extract inner steps from expect(...).toPass() callback bodies.
function extractToPassSteps(callExpr, ctx, testCtx, code) {
  if (!t.isCallExpression(callExpr) || !t.isMemberExpression(callExpr.callee)) return false;

  const matcher = callExpr.callee.property.name || callExpr.callee.property.value;
  if (matcher !== "toPass") return false;

  let expectCall = callExpr.callee.object;

  // Handle optional .not chain: expect(fn).not.toPass()
  if (t.isMemberExpression(expectCall)) {
    const midProp = expectCall.property.name || expectCall.property.value;
    if (midProp === "not" && t.isCallExpression(expectCall.object)) {
      expectCall = expectCall.object;
    }
  }

  if (!t.isCallExpression(expectCall)) return false;

  const expectCallee = expectCall.callee;
  let isExpect = false;
  if (t.isIdentifier(expectCallee) && expectCallee.name === "expect") isExpect = true;
  if (t.isMemberExpression(expectCallee) && t.isIdentifier(expectCallee.object) && expectCallee.object.name === "expect") {
    isExpect = true;
  }
  if (!isExpect || expectCall.arguments.length === 0) return false;

  const subjectNode = expectCall.arguments[0];
  if (t.isArrowFunctionExpression(subjectNode) || t.isFunctionExpression(subjectNode)) {
    extractStepsFromFn(subjectNode, ctx, testCtx, code);
    return true;
  }

  return false;
}

// ---------------------------------------------------------------------------
// Match a call expression to a structured step
// ---------------------------------------------------------------------------
function matchCallToStep(callExpr, ctx, code) {
  const callee = callExpr.callee;
  const args_ = callExpr.arguments;

  // ---- page.goto(url) ----
  if (isMemberCall(callee, "page", "goto") || isThisPageCall(callee, "goto")) {
    return {
      type: "navigate",
      action: "goto",
      url: resolveValue(args_[0], ctx),
      description: `Navigate to ${resolveValue(args_[0], ctx)}`,
    };
  }

  // ---- Network routing / interception: page.route(), context.route(), etc. ----
  const networkStep = matchNetworkRouting(callExpr, ctx, code);
  if (networkStep) return networkStep;

  // ---- First-class Playwright pattern translations ----
  const playwrightPattern = matchPlaywrightPattern(callExpr, ctx, code);
  if (playwrightPattern) return playwrightPattern;

  // ---- page.click / page.locator().click() ----
  const pageAction = matchPageAction(callExpr, ctx, code);
  if (pageAction) return pageAction;

  // ---- API: request.post/get/put/delete/patch ----
  const apiStep = matchAPICall(callExpr, ctx, code);
  if (apiStep) {
    ctx.apiCalls.push(apiStep);
    return apiStep;
  }

  // ---- expect(...) assertions (including expect.poll) ----
  const assertStep = matchExpect(callExpr, ctx, code);
  if (assertStep) return assertStep;

  // ---- Helper call: fixture.method() or obj.method() ----
  if (t.isMemberExpression(callee) && t.isIdentifier(callee.object) && t.isIdentifier(callee.property)) {
    const objName = callee.object.name;
    const methodName = callee.property.name;
    // Skip known objects that are handled above
    const knownObjects = new Set(["page", "request", "expect", "test", "console", "JSON", "Math", "Date", "Object", "Array", "Promise"]);
    if (!knownObjects.has(objName)) {
      // If this object is a known Playwright locator variable but the method is not a
      // recognized PAGE_ACTIONS entry, emit a distinct unresolved_locator step rather than
      // a helper_call — the user needs a different message and it should not go through the
      // helper resolver or AI expander.
      if (ctx.localLocators && ctx.localLocators[objName]) {
        // ---- locatorVar.evaluate(fn) — recognized Playwright pattern ----
        // Simple inline single-arg fn with CSS selector → js_eval (DOM-context executable).
        // Variable reference, multi-arg fn, or XPath-resolved selector → framework_runtime_required.
        if (methodName === "evaluate" && args_.length === 1) {
          const locInfo = ctx.localLocators[objName];
          const fnArg = args_[0];
          const isInlineArrow = t.isArrowFunctionExpression(fnArg) || t.isFunctionExpression(fnArg);
          const isSingleParam = isInlineArrow && fnArg.params.length === 1;
          // Downgrade XPath-resolved locators at parse time — document.querySelector is CSS-only.
          // This prevents showing a green-but-broken js_eval step in the UI.
          const isXPathSelector = locInfo.selector && (
            locInfo.selector.startsWith("//") || locInfo.selector.startsWith("/")
          );

          if (!isInlineArrow || !isSingleParam || isXPathSelector) {
            const reason = !isInlineArrow ? "evaluate_variable_ref"
              : !isSingleParam ? "evaluate_multi_arg"
              : "evaluate_xpath_selector";
            return {
              type: "framework_runtime_required",
              action: "evaluate_complex",
              target: objName,
              description: `locator.evaluate() — requires Playwright compatibility runtime (${reason})`,
              metadata: {
                raw_source: code.slice(callExpr.start, callExpr.end),
                framework: "playwright",
                capability: "evaluate_complex",
                reason,
                locator_var: objName,
                locator_selector: locInfo.selector,
              },
            };
          }

          const fnSource = code.slice(fnArg.start, fnArg.end);
          return {
            type: "js_eval",
            action: "js_eval",
            selector: locInfo.selector,
            selectorType: locInfo.selectorType,
            target: objName,
            description: `Evaluate JS on "${locInfo.selector}": ${_truncateSrc(fnSource, 60)}`,
            metadata: {
              raw_source: code.slice(callExpr.start, callExpr.end),
              fn_source: fnSource,
              js_context: "element",
              locator_var: objName,
              locator_selector: locInfo.selector,
            },
          };
        }

        // Pure locator narrowing (e.g. standalone `skeletonLocator.locator(...)` without
        // assignment): the variable declaration handler should have caught this via
        // tryExtractPureLocator, but if we reach here it means there's no assignment
        // target. Since this is just a chain builder — not a terminal action — skip it.
        if (LOCATOR_METHODS.has(methodName)) {
          return null;
        }
        const locInfo = ctx.localLocators[objName];
        return {
          type: "unresolved_locator",
          action: `${objName}.${methodName}`,
          selector: locInfo.selector,
          selectorType: locInfo.selectorType,
          target: objName,
          value: args_.map((a) => resolveValue(a, ctx)).join(", "),
          description: `${methodName} on "${locInfo.selector}"`,
          metadata: {
            raw_source: code.slice(callExpr.start, callExpr.end),
            locator_var: objName,
            locator_method: methodName,
            locator_selector: locInfo.selector,
          },
        };
      }
      return {
        type: "helper_call",
        action: `${objName}.${methodName}`,
        target: objName,
        value: args_.map((a) => resolveValue(a, ctx)).join(", "),
        description: `Call ${objName}.${methodName}(${args_.map((a) => resolveValue(a, ctx)).join(", ")})`,
        selector: methodName,
        selectorType: "helper",
        metadata: { raw_source: code.slice(callExpr.start, callExpr.end) },
      };
    }
  }

  // ---- this.methodName() — internal class method calls ----
  if (t.isMemberExpression(callee) && t.isThisExpression(callee.object) && t.isIdentifier(callee.property)) {
    const methodName = callee.property.name;
    // Skip known page methods already handled above
    if (methodName !== "page") {
      return {
        type: "internal_method_call",
        action: methodName,
        target: "this",
        value: args_.map((a) => resolveValue(a, ctx)).join(", "),
        description: `Call this.${methodName}(${args_.map((a) => resolveValue(a, ctx)).join(", ")})`,
      };
    }
  }

  // ---- Standalone function call: createDefaultTodos(page), loginUser(page, credentials), etc. ----
  // These are bare identifier calls (no dot), typically helper functions imported from
  // other files or defined at the top of the spec file.  Emit a helper_call so the
  // helper resolver (Stage 4c) can inline them via the StandaloneHelperMap.
  if (t.isIdentifier(callee)) {
    const fnName = callee.name;
    // Skip built-ins, test framework globals, and any name that starts with a lower-case
    // letter that would be a variable/constant reference rather than a helper function.
    const skipNames = new Set([
      "require", "import", "setTimeout", "clearTimeout", "setInterval", "clearInterval",
      "parseInt", "parseFloat", "isNaN", "isFinite", "String", "Number", "Boolean",
      "Array", "Object", "Promise", "Error", "Map", "Set", "Symbol",
      "console", "JSON", "Math", "Date", "RegExp",
      "expect", "test", "it", "describe", "beforeEach", "afterEach", "beforeAll", "afterAll",
    ]);
    if (!skipNames.has(fnName)) {
      return {
        type: "helper_call",
        action: fnName,
        target: fnName,
        value: args_.map((a) => resolveValue(a, ctx)).join(", "),
        description: `Call ${fnName}(${args_.map((a) => resolveValue(a, ctx)).join(", ")})`,
        selector: fnName,
        selectorType: "helper",
        metadata: { raw_source: code.slice(callExpr.start, callExpr.end) },
      };
    }
  }

  return null;
}

// ---------------------------------------------------------------------------
// page.* action matching
// ---------------------------------------------------------------------------
const PAGE_ACTIONS = new Set([
  "click", "dblclick", "fill", "type", "press", "check", "uncheck",
  "selectOption", "hover", "focus", "blur", "scrollIntoViewIfNeeded",
  "screenshot", "waitForSelector", "waitForTimeout", "waitForURL",
  "pressSequentially", "setInputFiles",
]);

const LOCATOR_METHODS = new Set([
  "getByTestId", "getByRole", "getByText", "getByPlaceholder",
  "getByLabel", "getByAltText", "getByTitle", "locator", "nth", "first", "last",
]);

// ---------------------------------------------------------------------------
// Local locator variable tracking
// ---------------------------------------------------------------------------
// Detects pure locator declarations like:
//   const activeLink   = page.getByRole('link', { name: 'Active' })
//   const todos        = page.locator('.todo-list li')
//   const cardImg      = skeletonLocator.locator('.card-img-wrapper')  ← chained
// and stores them so later uses (activeLink.click(), todos.nth(0).fill(...))
// can be resolved to concrete selectors instead of being misclassified
// as unresolved helper calls.
// Chained locators (rooted at another local locator variable) are also supported.

function tryExtractPureLocator(callExpr, ctx) {
  if (!t.isCallExpression(callExpr)) return null;
  const chain = flattenMemberChain(callExpr);
  if (!chain) return null;
  const { object, calls } = chain;

  // Must be rooted at `page`, `this.page`, or a known local locator variable
  // (e.g. const cardImg = skeletonLocator.locator('.card-img-wrapper'))
  let rootSelector = null;
  let rootSelectorType = null;
  if (object === "page" || object === "this.page") {
    // Standard page root — no pre-existing selector
  } else if (ctx.localLocators && ctx.localLocators[object]) {
    rootSelector = ctx.localLocators[object].selector;
    rootSelectorType = ctx.localLocators[object].selectorType;
  } else {
    return null;
  }

  // Every call in the chain must be a locator builder — never a terminal page action
  if (calls.length === 0) return null;
  if (calls.some(c => PAGE_ACTIONS.has(c.method))) return null;
  if (!calls.every(c => LOCATOR_METHODS.has(c.method))) return null;

  // Walk the locator chain and resolve the final selector
  let selector = rootSelector;
  let selectorType = rootSelectorType;
  for (const { method, args: methodArgs } of calls) {
    const loc = resolveLocator(method, methodArgs, ctx);
    if (loc.nthFilter) {
      // nth/first/last: compose with the accumulated selector
      const composed = composeNthSelector(selector, selectorType, loc.nthFilter, loc.nthArg);
      if (composed) { selector = composed; selectorType = "css"; }
    } else if (loc.selector) {
      selector = composeDescendantSelector(selector, loc.selector);
      selectorType = "css";
    }
  }
  if (!selector) return null;
  return { selector, selectorType };
}

// ---------------------------------------------------------------------------
// First-class Playwright pattern translations
// Handles patterns that would otherwise be emitted as skipped stubs:
//   • page.waitForFunction(fn, arg)           → wait_for_function
//     ↳ with localStorage ref                 → assert_local_storage
//     ↳ with sessionStorage ref               → assert_session_storage
//   • expect.poll(fn).toXxx(val)              → expect_poll (or storage assertion)
//   • expect(await page.evaluate(fn)).toXxx() → assert_local_storage / assert_session_storage
// ---------------------------------------------------------------------------

function matchPlaywrightPattern(callExpr, ctx, code) {
  const callee = callExpr.callee;
  const args_ = callExpr.arguments;

  if (!callee) return null;

  // ── page.waitForFunction(fn, arg?) ──────────────────────────────────────
  if (t.isMemberExpression(callee)) {
    const method = callee.property.name || callee.property.value;
    const obj = callee.object;
    const isPage =
      (t.isIdentifier(obj) && obj.name === "page") ||
      (t.isMemberExpression(obj) &&
        t.isThisExpression(obj.object) &&
        (obj.property.name || obj.property.value) === "page");

    if (method === "waitForFunction" && isPage && args_.length >= 1) {
      return _buildWaitForFunctionStep(args_, ctx, code);
    }

    // ── page.evaluate(() => self-contained JS) ─────────────────────────────
    // Zero-param inline fn: no Playwright API objects needed, runs via chromedp.
    // Guarded at: isPage, single arg, inline fn, params.length === 0.
    // If the fn takes args (e.g. page.evaluate(n => ..., n)) it needs Playwright
    // for arg injection — let it fall through and become framework_runtime_required.
    if (method === "evaluate" && isPage && args_.length === 1) {
      const fnArg = args_[0];
      const isInlineFn = t.isArrowFunctionExpression(fnArg) || t.isFunctionExpression(fnArg);
      if (isInlineFn && fnArg.params.length === 0) {
        const fnSource = code.slice(fnArg.start, fnArg.end);
        return {
          type: "page_eval",
          action: "page_eval",
          description: `Evaluate JS in page context: ${_truncateSrc(fnSource, 60)}`,
          metadata: {
            raw_source: code.slice(callExpr.start, callExpr.end),
            fn_source: fnSource,
            js_context: "page",
          },
        };
      }
    }
  }

  // ── expect.poll(fn).toXxx(val) ──────────────────────────────────────────
  // The outer call is toXxx(val); callee.object is expect.poll(fn).
  if (t.isMemberExpression(callee) && t.isCallExpression(callee.object)) {
    const assertion = callee.property.name || callee.property.value;
    const innerCall = callee.object; // expect.poll(fn) or expect.poll(fn).not
    // Unwrap optional .not in the chain: expect.poll(fn).not.toBe(val)
    let pollCall = innerCall;
    if (
      t.isMemberExpression(innerCall.callee) &&
      (innerCall.callee.property.name || innerCall.callee.property.value) === "not" &&
      t.isCallExpression(innerCall.callee.object)
    ) {
      pollCall = innerCall.callee.object;
    }
    const pollCallee = pollCall.callee;
    if (
      t.isMemberExpression(pollCallee) &&
      t.isIdentifier(pollCallee.object) &&
      pollCallee.object.name === "expect" &&
      (pollCallee.property.name || pollCallee.property.value) === "poll" &&
      pollCall.arguments.length >= 1
    ) {
      return _buildExpectPollStep(callExpr, pollCall, assertion, ctx, code);
    }
  }

  // ── expect(await page.evaluate(fn)).toXxx(val) → storage assertion ──────
  if (t.isMemberExpression(callee) && t.isCallExpression(callee.object)) {
    const assertion = callee.property.name || callee.property.value;
    const innerCall = callee.object; // the expect(...) call
    // Skip if already identified as expect.poll above
    const innerCallee = innerCall.callee;
    if (
      t.isIdentifier(innerCallee) &&
      innerCallee.name === "expect" &&
      innerCall.arguments.length >= 1
    ) {
      let subject = innerCall.arguments[0];
      if (t.isAwaitExpression(subject)) subject = subject.argument;
      if (t.isCallExpression(subject)) {
        const step = _tryStorageAssertFromEvaluate(subject, callExpr, assertion, ctx, code);
        if (step) return step;
      }
    }
  }

  return null;
}

function _buildWaitForFunctionStep(args_, ctx, code) {
  const fn = args_[0];
  const arg = args_.length > 1 ? args_[1] : null;
  const fnSource =
    fn && fn.start != null && fn.end != null ? code.slice(fn.start, fn.end) : "[complex]";
  const expectedValue = arg ? resolveValue(arg, ctx) : "";

  const localKey = _extractStorageKey(fnSource, "localStorage");
  if (localKey) {
    return {
      type: "assert_local_storage",
      action: "assert_local_storage",
      selector: localKey,
      selectorType: "storage_key",
      value: expectedValue,
      target: `localStorage.${localKey}`,
      description: `Assert localStorage["${localKey}"]${expectedValue ? ` = ${expectedValue}` : " (condition)"}`,
      metadata: {
        storage_type: "local",
        storage_key: localKey,
        expected_value: expectedValue,
        fn_source: fnSource,
      },
    };
  }

  const sessionKey = _extractStorageKey(fnSource, "sessionStorage");
  if (sessionKey) {
    return {
      type: "assert_session_storage",
      action: "assert_session_storage",
      selector: sessionKey,
      selectorType: "storage_key",
      value: expectedValue,
      target: `sessionStorage.${sessionKey}`,
      description: `Assert sessionStorage["${sessionKey}"]${expectedValue ? ` = ${expectedValue}` : " (condition)"}`,
      metadata: {
        storage_type: "session",
        storage_key: sessionKey,
        expected_value: expectedValue,
        fn_source: fnSource,
      },
    };
  }

  return {
    type: "wait_for_function",
    action: "wait_for_function",
    selector: "",
    selectorType: "js_expression",
    value: expectedValue,
    target: "page",
    description: `Wait for JS condition: ${_truncateSrc(fnSource, 80)}`,
    metadata: {
      fn_source: fnSource,
      expected_value: expectedValue,
    },
  };
}

function _buildExpectPollStep(callExpr, pollCall, assertion, ctx, code) {
  const fn = pollCall.arguments[0];
  const expected =
    callExpr.arguments.length > 0 ? resolveValue(callExpr.arguments[0], ctx) : "";
  const fnSource =
    fn && fn.start != null && fn.end != null ? code.slice(fn.start, fn.end) : "[complex]";

  const localKey = _extractStorageKey(fnSource, "localStorage");
  if (localKey) {
    return {
      type: "assert_local_storage",
      action: "assert_local_storage",
      selector: localKey,
      selectorType: "storage_key",
      value: expected,
      target: `localStorage.${localKey}`,
      description: `Assert localStorage["${localKey}"] ${assertion} ${expected}`,
      metadata: {
        storage_type: "local",
        storage_key: localKey,
        expected_value: expected,
        assertion,
        fn_source: fnSource,
        via_poll: true,
      },
    };
  }

  const sessionKey = _extractStorageKey(fnSource, "sessionStorage");
  if (sessionKey) {
    return {
      type: "assert_session_storage",
      action: "assert_session_storage",
      selector: sessionKey,
      selectorType: "storage_key",
      value: expected,
      target: `sessionStorage.${sessionKey}`,
      description: `Assert sessionStorage["${sessionKey}"] ${assertion} ${expected}`,
      metadata: {
        storage_type: "session",
        storage_key: sessionKey,
        expected_value: expected,
        assertion,
        fn_source: fnSource,
        via_poll: true,
      },
    };
  }

  return {
    type: "expect_poll",
    action: "expect_poll",
    selector: "",
    selectorType: "js_expression",
    value: expected,
    target: "expect.poll",
    description: `Poll assertion: ${_truncateSrc(fnSource, 60)} ${assertion} ${expected}`,
    metadata: {
      fn_source: fnSource,
      assertion,
      expected_value: expected,
    },
  };
}

function _tryStorageAssertFromEvaluate(evalCall, outerCallExpr, assertion, ctx, code) {
  const evalCallee = evalCall.callee;
  if (!t.isMemberExpression(evalCallee)) return null;
  const method = evalCallee.property.name || evalCallee.property.value;
  const obj = evalCallee.object;
  const isPageEvaluate =
    method === "evaluate" &&
    (
      (t.isIdentifier(obj) && obj.name === "page") ||
      (t.isMemberExpression(obj) &&
        t.isThisExpression(obj.object) &&
        (obj.property.name || obj.property.value) === "page")
    );
  if (!isPageEvaluate || evalCall.arguments.length === 0) return null;

  const fn = evalCall.arguments[0];
  const fnSource =
    fn && fn.start != null && fn.end != null ? code.slice(fn.start, fn.end) : "[complex]";
  const expected =
    outerCallExpr.arguments.length > 0 ? resolveValue(outerCallExpr.arguments[0], ctx) : "";

  const localKey = _extractStorageKey(fnSource, "localStorage");
  if (localKey) {
    return {
      type: "assert_local_storage",
      action: "assert_local_storage",
      selector: localKey,
      selectorType: "storage_key",
      value: expected,
      target: `localStorage.${localKey}`,
      description: `Assert localStorage["${localKey}"] ${assertion} ${expected}`,
      metadata: {
        storage_type: "local",
        storage_key: localKey,
        expected_value: expected,
        assertion,
        fn_source: fnSource,
        via_evaluate: true,
      },
    };
  }

  const sessionKey = _extractStorageKey(fnSource, "sessionStorage");
  if (sessionKey) {
    return {
      type: "assert_session_storage",
      action: "assert_session_storage",
      selector: sessionKey,
      selectorType: "storage_key",
      value: expected,
      target: `sessionStorage.${sessionKey}`,
      description: `Assert sessionStorage["${sessionKey}"] ${assertion} ${expected}`,
      metadata: {
        storage_type: "session",
        storage_key: sessionKey,
        expected_value: expected,
        assertion,
        fn_source: fnSource,
        via_evaluate: true,
      },
    };
  }

  return null;
}

/**
 * Extract a storage key name from a function source string.
 * Handles: localStorage['key'], localStorage["key"], localStorage.getItem('key'),
 *          JSON.parse(localStorage['key']), etc.
 */
function _extractStorageKey(fnSource, storageType) {
  const patterns = [
    new RegExp(`${storageType}\\s*\\.\\s*getItem\\s*\\(\\s*['"\`]([^'"\`]+)['"\`]\\s*\\)`),
    new RegExp(`${storageType}\\s*\\[\\s*['"\`]([^'"\`]+)['"\`]\\s*\\]`),
    new RegExp(`${storageType}\\s*\\.\\s*([a-zA-Z_$][a-zA-Z0-9_$]*)`),
  ];
  for (const re of patterns) {
    const m = fnSource.match(re);
    if (m && m[1]) return m[1];
  }
  return null;
}

/** Truncate + collapse whitespace in a source snippet for use in descriptions. */
function _truncateSrc(src, maxLen) {
  const clean = src.replace(/\s+/g, " ").trim();
  return clean.length > maxLen ? clean.slice(0, maxLen - 1) + "\u2026" : clean;
}

// Returns true if node contains only literal values (no free Identifier refs).
// Used to determine if a [complex] assertion expected value is self-contained.
function _isLiteralOnlyNode(node) {
  if (!node) return true;
  if (t.isStringLiteral(node) || t.isNumericLiteral(node) || t.isBooleanLiteral(node) || t.isNullLiteral(node)) return true;
  if (t.isRegExpLiteral(node)) return true;
  if (t.isArrayExpression(node)) return node.elements.every(el => el && _isLiteralOnlyNode(el));
  if (t.isObjectExpression(node)) return node.properties.every(p => t.isObjectProperty(p) && _isLiteralOnlyNode(p.value));
  // Identifier, CallExpression, MemberExpression, etc. → context-dependent
  return false;
}

// ---------------------------------------------------------------------------
// Network routing / interception pattern detection
// Detects: page.route(), context.route(), browser.newContext(),
//          request.newContext(), *.dispose(), page.waitForResponse(),
//          page.routeFromHAR(), route.fulfill(), route.abort(), route.continue()
// ---------------------------------------------------------------------------
const NETWORK_ROUTE_PATTERNS = {
  route:            { objects: ["page", "context"],  action: "set_route_handler",    label: "Intercept route" },
  routeFromHAR:     { objects: ["page", "context"],  action: "route_from_har",       label: "Route from HAR" },
  unroute:          { objects: ["page", "context"],  action: "remove_route_handler", label: "Remove route handler" },
  waitForResponse:  { objects: ["page"],             action: "wait_for_response",    label: "Wait for response" },
  waitForRequest:   { objects: ["page"],             action: "wait_for_request",     label: "Wait for request" },
  // newContext moved to framework_runtime_required below — browser.newContext() requires the
  // Playwright compatibility runtime, not just network interception handling.
};

const ROUTE_HANDLER_METHODS = new Set(["fulfill", "abort", "continue", "fetch", "fallback"]);
const DISPOSE_METHODS = new Set(["dispose", "close"]);

/**
 * Derive a human-readable alias from a URL pattern.
 * e.g. "https://api.practicesoftwaretesting.com/products?**" → "product API"
 */
function deriveRouteAlias(url) {
  if (!url || url === "[complex]") return null;
  try {
    // Strip glob/regex patterns
    let clean = url.replace(/\*+/g, "").replace(/[?&]+$/, "").replace(/\?$/, "");
    // Try to extract path segment
    const match = clean.match(/\/([a-z][\w-]*)\s*$/i);
    if (match) {
      // "products" → "product", "users" → "user"
      let seg = match[1].replace(/-/g, " ");
      if (seg.endsWith("s") && seg.length > 3) seg = seg.slice(0, -1);
      return seg + " API";
    }
    // Fallback: use hostname
    const hostMatch = clean.match(/:\/\/(?:api\.)?([^./]+)/);
    if (hostMatch) return hostMatch[1] + " API";
  } catch { /* ignore */ }
  return null;
}

/**
 * Analyse the route handler callback body to extract behavior metadata.
 * Returns: { actions: string[], behavior: string, httpMethod: string|null }
 */
function analyzeRouteHandler(handlerNode) {
  const result = { actions: [], behavior: "unknown", httpMethod: null };
  if (!handlerNode) return result;

  const fn = t.isArrowFunctionExpression(handlerNode) || t.isFunctionExpression(handlerNode) ? handlerNode : null;
  if (!fn || !t.isBlockStatement(fn.body)) return result;

  const actionSet = new Set();

  function scanNode(node) {
    if (!node) return;
    if (t.isCallExpression(node) || (t.isAwaitExpression(node) && t.isCallExpression(node.argument))) {
      const call = t.isAwaitExpression(node) ? node.argument : node;
      const c = call.callee;
      if (t.isMemberExpression(c)) {
        const m = c.property.name || c.property.value;
        if (ROUTE_HANDLER_METHODS.has(m)) {
          actionSet.add(m);
        }
        // page.request.fetch or route.fetch
        if (m === "fetch") {
          actionSet.add("fetch");
        }
        // Detect HTTP method in fetch options
        if (m === "fetch" && call.arguments.length > 1) {
          const opts = call.arguments[1];
          if (t.isObjectExpression(opts)) {
            for (const prop of opts.properties) {
              if (t.isObjectProperty(prop) && (prop.key.name === "method" || prop.key.value === "method")) {
                const v = extractStaticValue(prop.value);
                if (v) result.httpMethod = String(v).toUpperCase();
              }
            }
          }
        }
      }
    }
    // Recurse into child nodes
    for (const key of Object.keys(node)) {
      if (key === "type" || key === "loc" || key === "start" || key === "end") continue;
      const child = node[key];
      if (Array.isArray(child)) {
        for (const item of child) {
          if (item && typeof item === "object" && item.type) scanNode(item);
        }
      } else if (child && typeof child === "object" && child.type) {
        scanNode(child);
      }
    }
  }

  for (const stmt of fn.body.body) {
    scanNode(stmt);
  }

  result.actions = Array.from(actionSet);
  // Determine high-level behavior
  if (actionSet.has("fulfill")) result.behavior = "fulfill";
  else if (actionSet.has("abort")) result.behavior = "abort";
  else if (actionSet.has("fetch") && actionSet.has("continue")) result.behavior = "fetch_and_continue";
  else if (actionSet.has("continue")) result.behavior = "continue";
  else if (actionSet.has("fetch")) result.behavior = "fetch";
  else if (actionSet.has("fallback")) result.behavior = "fallback";
  return result;
}

function matchNetworkRouting(callExpr, ctx, code) {
  const callee = callExpr.callee;
  const args_ = callExpr.arguments;

  if (!t.isMemberExpression(callee)) return null;

  const method = callee.property.name || callee.property.value;
  const obj = callee.object;

  // ---- page.route(pattern, handler), context.route(), page.routeFromHAR(), etc. ----
  if (t.isIdentifier(obj) && NETWORK_ROUTE_PATTERNS[method]) {
    const pat = NETWORK_ROUTE_PATTERNS[method];
    if (pat.objects.includes(obj.name)) {
      const rawValue = args_.length > 0 ? resolveValue(args_[0], ctx) : "";
      const isResolved = rawValue.startsWith("http") || rawValue.startsWith("/") || rawValue.includes("*");
      const variableName = (args_.length > 0 && t.isIdentifier(args_[0])) ? args_[0].name : null;
      const alias = deriveRouteAlias(rawValue);

      // Analyze handler callback for behavior metadata
      const handlerNode = args_.length > 1 ? args_[1] : null;
      const handlerInfo = (method === "route") ? analyzeRouteHandler(handlerNode) : { actions: [], behavior: "unknown", httpMethod: null };

      // Build descriptive title
      let description;
      if (method === "route" || method === "unroute") {
        const target = alias || (isResolved ? rawValue : (variableName || rawValue));
        description = `${pat.label}: ${target}`;
        if (handlerInfo.behavior !== "unknown" && method === "route") {
          const behaviorLabels = {
            fulfill: "respond with mock data",
            abort: "block request",
            fetch_and_continue: "intercept → fetch original → continue",
            continue: "passthrough (continue)",
            fetch: "fetch original response",
            fallback: "fallback to next handler",
          };
          description += ` (${behaviorLabels[handlerInfo.behavior] || handlerInfo.behavior})`;
        }
      } else if (method === "waitForResponse" || method === "waitForRequest") {
        const target = alias || (isResolved ? rawValue : (variableName || rawValue));
        description = `Wait for ${alias || "response"}: ${isResolved ? rawValue : target}`;
      } else {
        description = `${pat.label}: ${rawValue}`;
      }

      const step = {
        type: "network_route",
        action: pat.action,
        url: rawValue,
        target: `${obj.name}.${method}`,
        description,
        value: rawValue,
        selectorType: "network",
        metadata: {
          route_url: rawValue,
          route_url_resolved: isResolved,
          route_alias: alias,
          route_behavior: handlerInfo.behavior,
          handler_actions: handlerInfo.actions,
        },
      };
      if (variableName) step.metadata.route_variable = variableName;
      if (handlerInfo.httpMethod) step.metadata.http_method = handlerInfo.httpMethod;
      if (!isResolved && variableName) {
        step.metadata.unresolved_warning = `Route pattern '${variableName}' could not be resolved to a URL`;
        step.metadata.confidence_level = "low";
      } else {
        step.metadata.confidence_level = isResolved ? "high" : "medium";
      }
      return step;
    }
  }

  // ---- route.fulfill(), route.abort(), route.continue(), route.fetch() ----
  if (t.isIdentifier(obj) && ROUTE_HANDLER_METHODS.has(method)) {
    // Extract handler options if available (e.g. route.fulfill({ status: 200, body: '...' }))
    const meta = { handler_method: method };
    if (args_.length > 0 && t.isObjectExpression(args_[0])) {
      const opts = args_[0];
      for (const prop of opts.properties) {
        if (!t.isObjectProperty(prop)) continue;
        const key = prop.key.name || prop.key.value;
        const val = extractStaticValue(prop.value);
        if (key === "status") meta.response_status = val;
        if (key === "contentType") meta.content_type = val;
        if (key === "method") meta.http_method = String(val || "").toUpperCase();
      }
    }
    return {
      type: "network_route",
      action: `route_${method}`,
      target: `${obj.name}.${method}`,
      description: `Route handler: ${method}()` + (meta.response_status ? ` [status ${meta.response_status}]` : ""),
      selectorType: "network",
      metadata: meta,
    };
  }

  // ---- browser.newContext() / request.newContext() → framework_runtime_required ----
  // Moved out of NETWORK_ROUTE_PATTERNS — this is a Playwright framework capability,
  // not a network interception step.
  if (t.isIdentifier(obj) && method === "newContext") {
    if (obj.name === "browser" || obj.name === "request" || /Browser$/i.test(obj.name)) {
      return {
        type: "framework_runtime_required",
        action: "new_browser_context",
        target: `${obj.name}.newContext`,
        description: `browser.newContext() — requires Playwright compatibility runtime (browser_context_control)`,
        metadata: {
          raw_source: code.slice(callExpr.start, callExpr.end),
          framework: "playwright",
          capability: "browser_context_control",
          context_object: obj.name,
        },
      };
    }
  }

  // ---- context.newPage() / adminContext.newPage() → framework_runtime_required ----
  // HEURISTIC: matches variable names ending in "Context"/"Browser" or exactly "context"/"browser".
  // Does NOT match: ctx, page, request — too generic to assume browser context.
  if (t.isIdentifier(obj) && method === "newPage") {
    const n = obj.name;
    if (n === "context" || n === "browser" || /Context$/i.test(n) || /Browser$/i.test(n)) {
      return {
        type: "framework_runtime_required",
        action: "new_page_in_context",
        target: `${n}.newPage`,
        description: `context.newPage() — requires Playwright compatibility runtime (multi_context)`,
        metadata: {
          raw_source: code.slice(callExpr.start, callExpr.end),
          framework: "playwright",
          capability: "multi_context",
          context_object: n,
        },
      };
    }
  }

  // ---- *.dispose(), *.close() on context-like objects ----
  if (t.isIdentifier(obj) && DISPOSE_METHODS.has(method)) {
    const objName = obj.name;
    if (/context|ctx|apiContext|adminContext|customerContext|browser/i.test(objName)) {
      return {
        type: "network_route",
        action: "context_dispose",
        target: `${objName}.${method}`,
        description: `Dispose context: ${objName}.${method}()`,
        selectorType: "network",
        metadata: { lifecycle_action: "dispose", target_object: objName },
      };
    }
  }

  // ---- page.request.fetch(route.request()) — nested member call ----
  if (t.isMemberExpression(obj) && t.isIdentifier(obj.object) && t.isIdentifier(obj.property)) {
    const outerObj = obj.object.name;
    const innerProp = obj.property.name || obj.property.value;
    if (outerObj === "page" && innerProp === "request" && method === "fetch") {
      return {
        type: "network_route",
        action: "request_fetch",
        target: "page.request.fetch",
        description: "Fetch intercepted request via page.request",
        selectorType: "network",
        metadata: { handler_method: "fetch", fetch_type: "page_request" },
      };
    }
  }

  return null;
}

function matchPageAction(callExpr, ctx, code) {
  // Walk the member chain to find the action and selector
  const chain = flattenMemberChain(callExpr);
  if (!chain) return null;

  let { object, calls } = chain;

  // --- Resolve locator factory calls: this.getInput('email').fill('test') ---
  if (ctx.locatorFactories && object === "this" && calls.length >= 2) {
    const firstCall = calls[0];
    const factory = ctx.locatorFactories[firstCall.method];
    if (factory) {
      const factoryArgNode = firstCall.args[factory.paramIndex];
      if (factoryArgNode) {
        let loc;
        if (factory.roleArg) {
          // getByRole('role', { name: param }) — resolve manually since
          // the param is an Identifier that extractStaticValue can't handle
          const role = resolveValue(factory.roleArg, ctx);
          const nameVal = resolveValue(factoryArgNode, ctx);
          loc = { selector: `role=${role}[name="${nameVal}"]`, selectorType: "role" };
        } else {
          loc = resolveLocator(factory.locatorMethod, [factoryArgNode], ctx);
        }
        if (loc.selector) {
          return buildResolvedFieldStep(loc.selector, loc.selectorType, calls.slice(1), ctx);
        }
      }
    }
  }

  // --- Resolve class field locators: this.username.fill() ---
  if (ctx.classFields && object.startsWith("this.") && object !== "this.page") {
    const fieldName = object.slice(5); // strip "this."
    const fieldInfo = ctx.classFields[fieldName];
    if (fieldInfo) {
      return buildResolvedFieldStep(fieldInfo.selector, fieldInfo.selectorType, calls, ctx);
    }
  }

  // --- Resolve local locator variables: const activeLink = page.locator(...); activeLink.click() ---
  // Most common cause of false helper_call classification: a test-local locator variable
  // (e.g. `const activeLink = page.getByRole('link', {name:'Active'})`) is used as the
  // subject of an action call. Check ctx.localLocators before falling through to POM resolution.
  if (ctx.localLocators && ctx.localLocators[object]) {
    const locInfo = ctx.localLocators[object];
    const step = buildResolvedFieldStep(locInfo.selector, locInfo.selectorType, calls, ctx);
    if (step) return step;
    // Action method wasn't in PAGE_ACTIONS — fall through so matchCallToStep can emit
    // an unresolved_locator step with a proper error message instead of helper_call.
    return null;
  }

  // Accept "page", "this.page", or "<instance>.page" as the root.
  // Also support page-object chains rooted at test-local instances,
  // e.g. homePage.addToCart.click(), checkoutPage.address.fill(...)
  let pomRoot = null;
  if (object !== "page" && object !== "this.page" && !object.endsWith(".page")) {
    pomRoot = resolvePOMRoot(object, calls, ctx);
    if (!pomRoot) return null;
  }

  let selector = null;
  let selectorType = null;
  let action = null;
  let value = null;
  let actionArgs = [];

  for (const { method, args: methodArgs } of calls) {
    if (LOCATOR_METHODS.has(method)) {
      const loc = resolveLocator(method, methodArgs, ctx);
      if (loc.nthFilter) {
        const composed = composeNthSelector(selector, selectorType, loc.nthFilter, loc.nthArg);
        if (composed) { selector = composed; selectorType = "css"; }
      } else if (loc.selector) {
        // Compose as CSS descendant when there is already a parent context.
        selector = composeDescendantSelector(selector, loc.selector);
        selectorType = "css";
      }
    } else if (PAGE_ACTIONS.has(method)) {
      action = method;
      actionArgs = methodArgs;
    }
  }

  // If this is a page-object rooted chain, use resolved selector from class fields
  // or a stable chain fallback so the flow remains visible/imported.
  if (!selector && pomRoot && pomRoot.selector) {
    selector = pomRoot.selector;
    selectorType = pomRoot.selectorType || "pom";
  }

  if (!action) return null;

  // For direct page.action(selector, ...) calls without a preceding locator,
  // the first arg is the selector (e.g., page.click('#btn'), page.fill('#input', 'val'))
  if (!selector && actionArgs.length > 0) {
    const SELECTOR_ACTIONS = new Set(["click", "dblclick", "fill", "type", "press", "check", "uncheck",
      "selectOption", "hover", "focus", "blur", "pressSequentially", "setInputFiles"]);
    if (SELECTOR_ACTIONS.has(action)) {
      selector = resolveValue(actionArgs[0], ctx);
      selectorType = guessSelectorType(selector);
      // Shift args: for fill/type, value is arg[1]
      actionArgs = actionArgs.slice(1);
    }
  }

  // Extract value for fill/type/press actions
  if ((action === "fill" || action === "type" || action === "pressSequentially" || action === "press") && actionArgs.length > 0) {
    value = resolveValue(actionArgs[0], ctx);
  }

  // For waitForSelector, the first arg is the selector
  if (action === "waitForSelector" && actionArgs.length > 0 && !selector) {
    selector = resolveValue(actionArgs[0], ctx);
    selectorType = guessSelectorType(selector);
  }

  // For waitForTimeout, the first arg is the timeout value
  if (action === "waitForTimeout" && actionArgs.length > 0) {
    value = resolveValue(actionArgs[0], ctx);
  }

  // Map Playwright action to step type
  const typeMap = {
    click: "click", dblclick: "dblclick", fill: "fill", type: "fill",
    press: "press_key", check: "check", uncheck: "uncheck",
    selectOption: "select", hover: "hover", focus: "focus", blur: "blur",
    screenshot: "screenshot", pressSequentially: "fill",
    setInputFiles: "upload",
    waitForSelector: "wait", waitForTimeout: "wait", waitForURL: "wait",
    scrollIntoViewIfNeeded: "scroll",
  };

  return {
    type: typeMap[action] || action,
    action,
    selector: selector || "",
    selectorType: selectorType || "css",
    value: value || "",
    target: selector || "",
    description: buildPageActionDesc(action, selector, value),
  };
}

// Resolve selectors for chains rooted at test-local page object instances.
// Examples:
//   homePage.addToCart.click() -> selector from HomePage.addToCart field
//   checkoutPage.address.fill() -> selector from CheckoutPage.address field
//   homePage.productId(id).click() -> fallback chain selector
function resolvePOMRoot(object, calls, ctx) {
  if (!ctx || !ctx.instanceClasses || !ctx.classDefs) return null;

  const parts = object.split(".");
  const instanceName = parts[0];
  const className = ctx.instanceClasses[instanceName];
  if (!className) return null;

  const classDef = ctx.classDefs[className] || {};
  const fields = classDef.fields || {};
  const factories = classDef.locatorFactories || {};

  // Case 1: instance.field.action() chains
  if (parts.length >= 2) {
    const fieldName = parts[1];
    const f = fields[fieldName];
    if (f && f.selector) {
      return { selector: f.selector, selectorType: f.selectorType || "css" };
    }
    return { selector: object, selectorType: "pom" };
  }

  // Case 2: instance.factory(arg).action() chains
  // Build selector from known locator factory when possible.
  if (calls.length > 0) {
    const first = calls[0];
    const factory = factories[first.method];
    if (factory) {
      const argNode = first.args[factory.paramIndex];
      if (argNode) {
        if (factory.roleArg) {
          const role = resolveValue(factory.roleArg, ctx);
          const nameVal = resolveValue(argNode, ctx);
          return { selector: `role=${role}[name="${nameVal}"]`, selectorType: "role" };
        }
        const loc = resolveLocator(factory.locatorMethod, [argNode], ctx);
        if (loc && loc.selector) {
          return { selector: loc.selector, selectorType: loc.selectorType || "css" };
        }
      }
    }

    // Fallback for instance.method(...).action()
    const argText = (first.args || []).map((a) => resolveValue(a, ctx)).join(", ");
    const fallback = `${instanceName}.${first.method}(${argText})`;
    return { selector: fallback, selectorType: "pom" };
  }

  return { selector: object, selectorType: "pom" };
}

// Build a step from a resolved selector (field or locator factory) + remaining call chain
function buildResolvedFieldStep(selector, selectorType, calls, ctx) {
  const typeMap = {
    click: "click", dblclick: "dblclick", fill: "fill", type: "fill",
    press: "press_key", check: "check", uncheck: "uncheck",
    selectOption: "select", hover: "hover", focus: "focus", blur: "blur",
    screenshot: "screenshot", pressSequentially: "fill",
    setInputFiles: "upload",
    waitForSelector: "wait", waitForTimeout: "wait", waitForURL: "wait",
    scrollIntoViewIfNeeded: "scroll",
  };

  // Apply any additional locator narrowing in the chain
  let resolvedSelector = selector;
  let resolvedType = selectorType || "css";
  let action = null;
  let actionArgs = [];

  for (const { method, args: methodArgs } of calls) {
    if (LOCATOR_METHODS.has(method)) {
      const loc = resolveLocator(method, methodArgs, ctx);
      if (loc.nthFilter) {
        const composed = composeNthSelector(resolvedSelector, resolvedType, loc.nthFilter, loc.nthArg);
        if (composed) { resolvedSelector = composed; resolvedType = "css"; }
      } else if (loc.selector) {
        // Compose as CSS descendant when there is already a parent context.
        // This preserves nth-filter context (e.g. todoItems.nth(1).getByRole('checkbox')
        // → "[data-testid=todo-item]:nth-child(2) input[type=checkbox]" not just "role=checkbox").
        resolvedSelector = composeDescendantSelector(resolvedSelector, loc.selector);
        resolvedType = "css";
      }
    } else if (PAGE_ACTIONS.has(method)) {
      action = method;
      actionArgs = methodArgs;
    }
  }

  if (!action) return null;

  let value = null;
  if ((action === "fill" || action === "type" || action === "pressSequentially" || action === "press") && actionArgs.length > 0) {
    value = resolveValue(actionArgs[0], ctx);
  }

  return {
    type: typeMap[action] || action,
    action,
    selector: resolvedSelector,
    selectorType: resolvedType,
    value: value || "",
    target: resolvedSelector,
    description: buildPageActionDesc(action, resolvedSelector, value),
  };
}

function buildPageActionDesc(action, selector, value) {
  if (action === "fill" && value) return `Fill "${selector}" with "${value}"`;
  if (action === "click") return `Click "${selector}"`;
  if (action === "waitForSelector") return `Wait for selector "${selector || value}"`;
  if (action === "waitForTimeout") return `Wait ${value}ms`;
  return `${action} on "${selector}"${value ? ` with "${value}"` : ""}`;
}

function resolveLocator(method, args_, ctx) {
  const arg = args_.length > 0 ? resolveValue(args_[0], ctx) : "";
  switch (method) {
    case "getByTestId":
      return { selector: `[data-testid="${arg}"]`, selectorType: "testid" };
    case "getByRole": {
      const name = args_.length > 1 ? extractNameOpt(args_[1]) : null;
      return {
        selector: name ? `role=${arg}[name="${name}"]` : `role=${arg}`,
        selectorType: "role",
      };
    }
    case "getByText":
      return { selector: `text=${arg}`, selectorType: "text" };
    case "getByPlaceholder":
      return { selector: `[placeholder="${arg}"]`, selectorType: "css" };
    case "getByLabel":
      return { selector: `label=${arg}`, selectorType: "label" };
    case "locator":
      return { selector: arg, selectorType: guessSelectorType(arg) };
    // nth/first/last are index filters on the current locator — handled at the
    // chain-walk level via composeNthSelector; return a sentinel here.
    case "nth":
    case "first":
    case "last":
      return { selector: null, selectorType: "css", nthFilter: method, nthArg: arg };
    default:
      return { selector: arg, selectorType: "css" };
  }
}

// Convert a Playwright selector (role=X, text=X, etc.) to a plain CSS selector
// suitable for use as a CSS descendant (e.g. after a parent CSS context).
// Returns null if the selector cannot be expressed as plain CSS.
function childSelectorToCSS(sel) {
  if (!sel) return null;
  // Already plain CSS (attribute selector, class, id, tag, data-* …)
  if (!sel.startsWith('role=') && !sel.startsWith('text=') &&
      !sel.startsWith('label=') && !sel.startsWith('aria/')) {
    return sel;
  }
  if (sel.startsWith('role=')) {
    const m = /^role=(\w+)(?:\[name="([^"]+)"\])?$/.exec(sel);
    if (!m) return null;
    const role = m[1], name = m[2];
    switch (role) {
      case 'checkbox': return 'input[type="checkbox"]';
      case 'radio':    return 'input[type="radio"]';
      case 'button':   return name ? `button[aria-label="${name}"]` : 'button';
      case 'textbox':
        if (name) return `input[aria-label="${name}"], input[placeholder="${name}"], input.edit`;
        return 'input, textarea';
      case 'link':     return name ? `a[aria-label="${name}"]` : 'a';
      case 'listitem': return 'li';
      case 'img':      return name ? `img[alt="${name}"]` : 'img';
      default:         return `[role="${role}"]`;
    }
  }
  // text= / label= / aria/: can't embed in CSS descendant context
  return null;
}

// Compose parentSelector + child locator selector as a CSS descendant.
// Handles comma-separated child alternatives by prefixing each with the parent.
// Falls back to child alone if composition isn't possible.
function composeDescendantSelector(parent, childSel) {
  const childCSS = childSelectorToCSS(childSel);
  if (!childCSS) return childSel; // can't compose — return child alone
  if (!parent) return childCSS;
  if (childCSS.includes(',')) {
    const parts = childCSS.split(',').map(p => `${parent} ${p.trim()}`);
    return parts.join(', ');
  }
  return `${parent} ${childCSS}`;
}

// Compose a base selector with an nth/first/last filter.
// Returns a CSS :nth-child(n+1) selector for CSS bases, or an XPath predicate for XPath.
function composeNthSelector(base, selectorType, nthFilter, nthArg) {
  if (!base) return null;
  let index = 0; // 0-based Playwright index
  if (nthFilter === "first") index = 0;
  else if (nthFilter === "last") return null; // can't easily express last in CSS without JS
  else index = parseInt(nthArg, 10) || 0;

  if (selectorType === "xpath" || (base.startsWith("//") || base.startsWith("("))) {
    // XPath: [n+1] position predicate
    return `(${base})[${index + 1}]`;
  }
  // CSS: :nth-child is 1-based, but :nth-of-type won't work generically.
  // Use nth-child with n+1 offset.
  return `${base}:nth-child(${index + 1})`;
}

function extractNameOpt(node) {
  if (t.isObjectExpression(node)) {
    for (const prop of node.properties) {
      if (t.isObjectProperty(prop) && propKeyName(prop) === "name") {
        return extractStaticValue(prop.value);
      }
    }
  }
  return null;
}

function guessSelectorType(sel) {
  if (!sel) return "css";
  if (sel.startsWith("//") || sel.startsWith("xpath=")) return "xpath";
  if (sel.startsWith("text=")) return "text";
  if (sel.startsWith("role=")) return "role";
  if (sel.includes("[data-testid")) return "testid";
  return "css";
}

// ---------------------------------------------------------------------------
// API call matching: request.post/get/put/delete/patch
// ---------------------------------------------------------------------------
function matchAPICall(callExpr, ctx, code) {
  const callee = callExpr.callee;
  if (!t.isMemberExpression(callee)) return null;

  const obj = memberToString(callee.object);
  if (!obj || (!obj.endsWith("request") && obj !== "request" && obj !== "this.request")) return null;

  const method = callee.property.name || callee.property.value;
  const httpMethods = ["get", "post", "put", "delete", "patch", "head", "fetch"];
  if (!httpMethods.includes(method)) return null;

  const args_ = callExpr.arguments;
  const url = args_.length > 0 ? resolveValue(args_[0], ctx) : "";

  let headers = {};
  let body = null;

  // Second arg is options object { data: {...}, headers: {...} }
  if (args_.length > 1 && t.isObjectExpression(args_[1])) {
    for (const prop of args_[1].properties) {
      const key = propKeyName(prop);
      if (key === "data" || key === "body") {
        body = extractObjectDeep(prop.value, ctx);
      } else if (key === "headers") {
        headers = extractObjectShallow(prop.value, ctx);
      }
    }
  }

  return {
    type: "api",
    action: `api_${method}`,
    method: method.toUpperCase(),
    url,
    headers,
    body,
    description: `API ${method.toUpperCase()} ${url}`,
  };
}

// ---------------------------------------------------------------------------
// expect() assertion matching
// ---------------------------------------------------------------------------
function matchExpect(callExpr, ctx, code) {
  // expect(x).toBe(y), expect(x).toHaveText(y), expect(x).not.toBeVisible(), etc.
  const callee = callExpr.callee;
  if (!t.isMemberExpression(callee)) return null;

  // Walk up through possible .not chain: expect(x).not.toBeVisible() → callee is .toBeVisible, callee.object is .not
  let negated = false;
  let expectCall = callee.object;
  const assertion = callee.property.name || callee.property.value || "";

  // Check for .not: expect(x).not.toBeVisible() — callee.object is expect(x).not
  if (t.isMemberExpression(expectCall)) {
    const midProp = expectCall.property.name || expectCall.property.value;
    if (midProp === "not" && t.isCallExpression(expectCall.object)) {
      negated = true;
      expectCall = expectCall.object;
    }
  }

  if (!t.isCallExpression(expectCall)) return null;
  const expectCallee = expectCall.callee;

  // Check if the inner callee is "expect" or "expect.soft"
  let isExpect = false;
  let isSoft = false;
  if (t.isIdentifier(expectCallee) && expectCallee.name === "expect") isExpect = true;
  if (t.isMemberExpression(expectCallee) && t.isIdentifier(expectCallee.object) && expectCallee.object.name === "expect") {
    isExpect = true;
    const mod = expectCallee.property.name || expectCallee.property.value;
    if (mod === "soft") isSoft = true;
  }
  if (!isExpect) return null;

  const subjectNode = expectCall.arguments.length > 0 ? expectCall.arguments[0] : null;
  const subject = subjectNode ? resolveValue(subjectNode, ctx) : "";
  const expected = callExpr.arguments.length > 0 ? resolveValue(callExpr.arguments[0], ctx) : "";

  // Extract locator info from the subject for human-readable descriptions
  const locInfo = extractAssertionLocatorInfo(subjectNode, ctx);

  // Build the original Playwright expression for metadata
  const negStr = negated ? ".not" : "";
  const softStr = isSoft ? ".soft" : "";
  const expectedStr = expected ? `(${expected})` : "()";
  const matcherExpression = `expect${softStr}(${subject})${negStr}.${assertion}${expectedStr}`;

  // Build a human-readable description
  const description = buildAssertionDescription(assertion, negated, locInfo, expected, subject);

  // Downgrade [complex] assertion expected values at parse time.
  // [complex] means resolveValue() couldn't reduce the expected arg to a string.
  if (expected === "[complex]" && callExpr.arguments.length > 0) {
    const expectedNode = callExpr.arguments[0];
    const rawSrc = code.slice(callExpr.start, callExpr.end);
    if (_isLiteralOnlyNode(expectedNode)) {
      // Self-contained: array/object/regex of literals only — no free var refs needed.
      return {
        type: "code_exec",
        action: "code_exec",
        description: `Execute as code: ${_truncateSrc(rawSrc, 80)}`,
        metadata: {
          raw_source: rawSrc,
          framework: "playwright",
          capability: "complex_assertion",
          original_action: assertion,
          selector: locInfo.selector || "",
        },
      };
    } else {
      // Context-dependent: references identifiers, computed values, etc.
      return {
        type: "framework_runtime_required",
        action: "complex_assertion",
        description: `Assert (context-dependent value) — requires runtime: ${_truncateSrc(rawSrc, 60)}`,
        metadata: {
          raw_source: rawSrc,
          framework: "playwright",
          capability: "context_dependent",
          original_action: assertion,
          selector: locInfo.selector || "",
        },
      };
    }
  }

  return {
    type: "assert",
    action: assertion,
    target: subject,
    value: expected,
    selector: locInfo.selector || "",
    selectorType: locInfo.selectorType || "",
    description,
    matcher_expression: matcherExpression,
    negated,
    subject_label: locInfo.label || "",
  };
}

// Extract locator info from the subject of an expect() call
function extractAssertionLocatorInfo(subjectNode, ctx) {
  if (!subjectNode) return {};

  // Simple identifier: expect(todoItems) — look up as local locator first
  if (t.isIdentifier(subjectNode)) {
    if (ctx.localLocators && ctx.localLocators[subjectNode.name]) {
      const li = ctx.localLocators[subjectNode.name];
      return { selector: li.selector, selectorType: li.selectorType, label: subjectNode.name, kind: "locator" };
    }
    return { label: subjectNode.name, kind: "identifier" };
  }

  // Call expression chain: page.locator('x'), todoItems.nth(1), todoItems.nth(1).locator('.view')
  if (t.isCallExpression(subjectNode)) {
    const chain = flattenMemberChain(subjectNode);
    if (chain) {
      const { object, calls } = chain;

      // Resolve the root object to a base selector (page = no base, localLocator = pre-known selector)
      let selector = null;
      let selectorType = null;
      if (object === "page" || object === "this.page") {
        // Standard Playwright page root — selector starts empty
      } else if (ctx.localLocators && ctx.localLocators[object]) {
        selector = ctx.localLocators[object].selector;
        selectorType = ctx.localLocators[object].selectorType;
      }

      // Walk the chain applying locator methods with nth/descendant awareness
      let label = null;
      for (const { method, args: mArgs } of calls) {
        if (!LOCATOR_METHODS.has(method)) continue;
        const loc = resolveLocator(method, mArgs, ctx);
        if (loc.nthFilter) {
          // nth/first/last: compose with the accumulated selector
          const composed = composeNthSelector(selector, selectorType, loc.nthFilter, loc.nthArg);
          if (composed) { selector = composed; selectorType = "css"; }
        } else if (loc.selector) {
          // Descendant locator (.locator('.view'), .getByRole(...), etc.)
          // Use composeDescendantSelector so role= / text= children are resolved
          // to plain CSS before being appended to the accumulated parent context.
          selector = composeDescendantSelector(selector, loc.selector);
          selectorType = "css";
          label = buildLocatorLabel(method, mArgs, ctx);
        }
      }

      // If no locator found at all, fall back to the full chain as label
      if (!label) {
        const fullChain = calls.map(c => c.method).join(".");
        label = `${object}.${fullChain}`;
      }
      return { selector, selectorType, label, kind: "locator" };
    }
  }

  // Member expression: response.status (no call)
  if (t.isMemberExpression(subjectNode)) {
    const str = memberToString(subjectNode);
    return { label: str || "[expression]", kind: "member" };
  }

  return {};
}

// Build a human-friendly label for a locator method
function buildLocatorLabel(method, args, ctx) {
  const argVal = args.length > 0 ? resolveValue(args[0], ctx) : "";
  switch (method) {
    case "getByTestId": return `[${argVal}]`;
    case "getByRole": {
      const nameOpt = args.length > 1 ? extractNameOpt(args[1]) : null;
      return nameOpt ? `"${nameOpt}" ${argVal}` : argVal;
    }
    case "getByText": return `"${argVal}" text`;
    case "getByPlaceholder": return `"${argVal}" input`;
    case "getByLabel": return `"${argVal}" field`;
    case "getByAltText": return `"${argVal}" image`;
    case "getByTitle": return `"${argVal}" element`;
    case "locator": return argVal;
    default: return argVal || method;
  }
}

// Build a human-readable assertion description
function buildAssertionDescription(matcher, negated, locInfo, expected, rawSubject) {
  const not = negated ? " not" : "";
  const label = locInfo.label || rawSubject || "element";

  // Clean label: strip {{ }} wrapper and (...)
  const cleanLabel = label.replace(/^\{\{/, "").replace(/\}\}$/, "").replace(/\(\.{3}\)$/, "");

  switch (matcher) {
    case "toBeVisible":
      return `Assert ${cleanLabel} is${not} visible`;
    case "toBeHidden":
      return `Assert ${cleanLabel} is${not} hidden`;
    case "toBeEnabled":
      return `Assert ${cleanLabel} is${not} enabled`;
    case "toBeDisabled":
      return `Assert ${cleanLabel} is${not} disabled`;
    case "toBeChecked":
      return `Assert ${cleanLabel} is${not} checked`;
    case "toBeEmpty":
      return `Assert ${cleanLabel} is${not} empty`;
    case "toBeFocused":
      return `Assert ${cleanLabel} is${not} focused`;
    case "toBeAttached":
      return `Assert ${cleanLabel} is${not} attached`;
    case "toBeEditable":
      return `Assert ${cleanLabel} is${not} editable`;
    case "toHaveCount":
      return `Assert ${cleanLabel} count is${not} ${expected}`;
    case "toHaveText":
      return `Assert ${cleanLabel} text is${not} "${expected}"`;
    case "toContainText":
      return `Assert ${cleanLabel}${not} contains "${expected}"`;
    case "toHaveValue":
      return `Assert ${cleanLabel} value is${not} "${expected}"`;
    case "toHaveAttribute":
      return `Assert ${cleanLabel}${not} has attribute ${expected}`;
    case "toHaveClass":
      return `Assert ${cleanLabel}${not} has class "${expected}"`;
    case "toHaveCSS":
      return `Assert ${cleanLabel}${not} has CSS ${expected}`;
    case "toHaveId":
      return `Assert ${cleanLabel} id is${not} "${expected}"`;
    case "toHaveTitle":
      return `Assert page title is${not} "${expected}"`;
    case "toHaveURL":
      return `Assert page URL${not} matches "${expected}"`;
    case "toBe":
      return `Assert ${cleanLabel} is${not} ${expected}`;
    case "toEqual":
      return `Assert ${cleanLabel}${not} equals ${expected}`;
    case "toBeTruthy":
      return `Assert ${cleanLabel} is${not} truthy`;
    case "toBeFalsy":
      return `Assert ${cleanLabel} is${not} falsy`;
    case "toBeNull":
      return `Assert ${cleanLabel} is${not} null`;
    case "toBeUndefined":
      return `Assert ${cleanLabel} is${not} undefined`;
    case "toBeNaN":
      return `Assert ${cleanLabel} is${not} NaN`;
    case "toBeGreaterThan":
      return `Assert ${cleanLabel} is${not} greater than ${expected}`;
    case "toBeLessThan":
      return `Assert ${cleanLabel} is${not} less than ${expected}`;
    case "toContain":
      return `Assert ${cleanLabel}${not} contains ${expected}`;
    case "toMatch":
      return `Assert ${cleanLabel}${not} matches ${expected}`;
    case "toHaveLength":
      return `Assert ${cleanLabel} length is${not} ${expected}`;
    case "toHaveScreenshot":
      return `Assert screenshot${not} matches${expected ? ` "${expected}"` : ""}`;
    default:
      return `Assert ${cleanLabel}${not} ${matcher}${expected ? ` ${expected}` : ""}`;
  }
}

// ---------------------------------------------------------------------------
// Dynamic data pattern detection
// ---------------------------------------------------------------------------
const DYNAMIC_PATTERNS = [
  { callee: "Date.now",       type: "timestamp" },
  { callee: "Date.now()",     type: "timestamp" },
  { callee: "Math.random",    type: "random" },
  { callee: "crypto.randomUUID", type: "uuid" },
  { regex: /faker\.\w+/,      type: "faker" },
  { regex: /uuid\s*\(/,       type: "uuid" },
  { regex: /uuidv4\s*\(/,     type: "uuid" },
  { regex: /nanoid\s*\(/,     type: "nanoid" },
  { regex: /randomBytes\s*\(/, type: "random_bytes" },
];

function detectDynamicPattern(path, ctx) {
  const node = path.node;
  // Match call expressions like Date.now(), faker.internet.email(), uuid()
  if (!t.isCallExpression(node)) return;

  const callee = node.callee;
  const calleeStr = memberToString(callee) || (t.isIdentifier(callee) ? callee.name : "");
  if (!calleeStr) return;

  for (const pat of DYNAMIC_PATTERNS) {
    if (pat.callee && calleeStr.startsWith(pat.callee.replace("()", ""))) {
      ctx.dynamicPatterns.push({ type: pat.type, expression: calleeStr + "()", loc: locOf(node) });
      return;
    }
    if (pat.regex && pat.regex.test(calleeStr)) {
      ctx.dynamicPatterns.push({ type: pat.type, expression: calleeStr + "()", loc: locOf(node) });
      return;
    }
  }

  // Also check if the callee was imported from a known dynamic module
  if (t.isIdentifier(callee)) {
    const importSrc = findImportSource(callee.name, ctx);
    if (importSrc === "uuid" || importSrc === "nanoid") {
      ctx.dynamicPatterns.push({ type: importSrc, expression: callee.name + "()", loc: locOf(node) });
    }
  }
}

function detectDynamicInExpr(expr, ctx) {
  if (!expr) return;
  // Unwrap await
  if (t.isAwaitExpression(expr)) expr = expr.argument;

  if (t.isCallExpression(expr)) {
    const callee = expr.callee;
    const calleeStr = memberToString(callee) || (t.isIdentifier(callee) ? callee.name : "");
    for (const pat of DYNAMIC_PATTERNS) {
      if (pat.callee && calleeStr.startsWith(pat.callee.replace("()", ""))) {
        ctx.dynamicPatterns.push({ type: pat.type, expression: calleeStr + "()", loc: locOf(expr) });
        return;
      }
      if (pat.regex && pat.regex.test(calleeStr)) {
        ctx.dynamicPatterns.push({ type: pat.type, expression: calleeStr + "()", loc: locOf(expr) });
        return;
      }
    }
    // Check import source for identifier calls (e.g., uuidv4 from 'uuid')
    if (t.isIdentifier(callee)) {
      const importSrc = findImportSource(callee.name, ctx);
      if (importSrc === "uuid" || importSrc === "nanoid") {
        ctx.dynamicPatterns.push({ type: importSrc, expression: callee.name + "()", loc: locOf(expr) });
        return;
      }
    }
  }
  // Template literals may contain dynamic calls
  if (t.isTemplateLiteral(expr)) {
    for (const e of expr.expressions) {
      detectDynamicInExpr(e, ctx);
    }
  }
}

// ---------------------------------------------------------------------------
// test.use() configuration extraction
// ---------------------------------------------------------------------------
function extractTestUseConfig(objNode, ctx) {
  if (!t.isObjectExpression(objNode)) return;
  for (const prop of objNode.properties) {
    const key = propKeyName(prop);
    if (key === "baseURL") {
      ctx.testUseConfig.baseURL = extractStaticValue(prop.value);
    } else if (key === "extraHTTPHeaders") {
      ctx.testUseConfig.extraHTTPHeaders = extractObjectShallow(prop.value, ctx);
    } else if (key === "storageState") {
      ctx.testUseConfig.storageState = extractStaticValue(prop.value);
    }
  }
}

// ---------------------------------------------------------------------------
// test.extend() fixture extraction — also detect fixture→class mapping
// ---------------------------------------------------------------------------
function extractFixtures(objNode, ctx) {
  if (!t.isObjectExpression(objNode)) return;
  for (const prop of objNode.properties) {
    const name = propKeyName(prop);
    if (name) {
      ctx.fixtures.push({ name, loc: locOf(prop) });

      // Try to detect: fixtureName: async ({ page }, use) => { await use(new ClassName(page)) }
      const fnVal = prop.value;
      if (t.isArrowFunctionExpression(fnVal) || t.isFunctionExpression(fnVal)) {
        const body = t.isBlockStatement(fnVal.body) ? fnVal.body : null;
        if (body) {
          for (const stmt of body.body) {
            // Look for: await use(new ClassName(...))
            const expr = t.isExpressionStatement(stmt)
              ? (t.isAwaitExpression(stmt.expression) ? stmt.expression.argument : stmt.expression)
              : null;
            if (expr && t.isCallExpression(expr)) {
              const calleeName = t.isIdentifier(expr.callee) ? expr.callee.name : null;
              if (calleeName === "use" && expr.arguments.length > 0) {
                const arg = expr.arguments[0];
                if (t.isNewExpression(arg) && t.isIdentifier(arg.callee)) {
                  ctx.fixtureClassMap.push({
                    fixtureName: name,
                    className: arg.callee.name,
                    loc: locOf(prop),
                  });
                }
              }
            }
          }
        }
      }
    }
  }
}

// ---------------------------------------------------------------------------
// Utility: flatten page.locator().click() chains
// ---------------------------------------------------------------------------
function flattenMemberChain(callExpr) {
  // Collect the chain of method calls: page.locator('x').click()
  const calls = [];
  let current = callExpr;

  while (t.isCallExpression(current)) {
    const callee = current.callee;
    if (!t.isMemberExpression(callee)) break;

    const method = callee.property.name || callee.property.value;
    calls.unshift({ method, args: current.arguments });
    current = callee.object;
  }

  // `current` should now be the root identifier (e.g., "page")
  const object = t.isIdentifier(current)
    ? current.name
    : t.isThisExpression(current)
      ? "this"
      : memberToString(current);
  if (!object) return null;

  return { object, calls };
}

// ---------------------------------------------------------------------------
// Value resolution helpers
// ---------------------------------------------------------------------------
function resolveValue(node, ctx) {
  if (!node) return "";

  // Await expressions — unwrap
  if (t.isAwaitExpression(node)) return resolveValue(node.argument, ctx);

  // String/number/boolean literals
  if (t.isStringLiteral(node)) return node.value;
  if (t.isNumericLiteral(node)) return String(node.value);
  if (t.isBooleanLiteral(node)) return String(node.value);
  if (t.isNullLiteral(node)) return "null";

  // Template literals
  if (t.isTemplateLiteral(node)) {
    let result = "";
    for (let i = 0; i < node.quasis.length; i++) {
      result += node.quasis[i].value.cooked || node.quasis[i].value.raw;
      if (i < node.expressions.length) {
        const exprVal = resolveValue(node.expressions[i], ctx);
        // Avoid double ${} wrapping — resolveValue already wraps process.env refs
        if (exprVal.startsWith("${")) {
          result += exprVal;
        } else {
          result += `\${${exprVal}}`;
        }
      }
    }
    return result;
  }

  // Identifier — check constants
  if (t.isIdentifier(node)) {
    const c = ctx.constants[node.name];
    if (c && (typeof c.value === "string" || typeof c.value === "number" || typeof c.value === "boolean")) {
      return String(c.value);
    }
    // Value is either not in constants or is a runtime-computed value (e.g. textContent()).
    // Wrap in {{}} so callers know this is a captured variable, not a literal string.
    return `{{${node.name}}}`;
  }

  // Member expression — process.env.X, object.property
  if (t.isMemberExpression(node)) {
    const str = memberToString(node);
    if (str && str.startsWith("process.env.")) {
      return `\${${str.slice(12)}}`;
    }
    return str || "[complex]";
  }

  // Binary expression (string concat)
  if (t.isBinaryExpression(node) && node.operator === "+") {
    return resolveValue(node.left, ctx) + resolveValue(node.right, ctx);
  }

  // Call expression — mark as unresolved
  if (t.isCallExpression(node)) {
    const callee = memberToString(node.callee) || (t.isIdentifier(node.callee) ? node.callee.name : "");
    if (callee) {
      ctx.unresolvedExpressions.push({
        expression: `${callee}(...)`,
        context: "value",
        loc: locOf(node),
      });
      return `{{${callee}(...)}}`;
    }
  }

  return "[complex]";
}

// ---------------------------------------------------------------------------
// Runtime capture: UI text/value/attribute and API JSON extraction
// ---------------------------------------------------------------------------

const UI_CAPTURE_METHODS = new Set(['textContent', 'innerText', 'inputValue', 'getAttribute']);

/**
 * Detect patterns like:
 *   const x = await page.getByTestId('foo').textContent()
 *   const x = await locator.inputValue()
 *   const x = await el.getAttribute('href')
 * and emit a capture_text / capture_value / capture_attribute step.
 */
function matchUICaptureStep(callExpr, varName, ctx) {
  if (!t.isMemberExpression(callExpr.callee)) return null;
  const method = callExpr.callee.property.name || callExpr.callee.property.value;
  if (!UI_CAPTURE_METHODS.has(method)) return null;

  // Extract selector from the locator chain that precedes the capture method.
  const locatorNode = callExpr.callee.object;
  let selector = '';
  let selectorType = 'css';

  if (t.isCallExpression(locatorNode)) {
    const chain = flattenMemberChain(locatorNode);
    if (chain) {
      for (const { method: m, args: mArgs } of chain.calls) {
        if (LOCATOR_METHODS.has(m) && mArgs.length > 0) {
          const loc = resolveLocator(m, mArgs, ctx);
          selector = loc.selector;
          selectorType = loc.selectorType;
        }
      }
    }
  } else if (t.isIdentifier(locatorNode)) {
    // `const x = await someLocator.textContent()` where someLocator was already resolved
    selector = `{{${locatorNode.name}}}`;
    selectorType = 'ref';
  }

  let stepType;
  if (method === 'inputValue') {
    stepType = 'capture_value';
  } else if (method === 'getAttribute') {
    stepType = 'capture_attribute';
  } else {
    stepType = 'capture_text'; // covers textContent and innerText
  }

  const meta = {
    runtime_var: varName,
    capture_source: 'ui_captured',
    capture_method: method,
    has_producer: true,
  };

  if (method === 'getAttribute' && callExpr.arguments.length > 0) {
    meta.attribute_name = resolveValue(callExpr.arguments[0], ctx);
  }

  const selectorLabel = selector || '(element)';
  const descriptions = {
    capture_text: `Capture text from "${selectorLabel}" → {{${varName}}}`,
    capture_value: `Capture input value from "${selectorLabel}" → {{${varName}}}`,
    capture_attribute: `Capture attribute "${meta.attribute_name}" from "${selectorLabel}" → {{${varName}}}`,
  };

  return {
    type: stepType,
    action: method,
    selector,
    selectorType,
    target: varName,
    resultVar: varName,
    description: descriptions[stepType] || `Capture ${method} → {{${varName}}}`,
    metadata: meta,
  };
}

/**
 * Detect patterns like:
 *   const id = (await response.json()).id     → extract specific field
 *   const body = await response.json()        → capture whole JSON body
 */
function tryMatchJSONExtract(declInit, varName, ctx) {
  // Pattern A: const x = (await response.json()).field
  // declInit is a MemberExpression whose object is an AwaitExpression of .json()
  if (t.isMemberExpression(declInit)) {
    const objNode = declInit.object;
    const propNode = declInit.property;
    const inner = t.isAwaitExpression(objNode) ? objNode.argument : objNode;
    if (t.isCallExpression(inner) && t.isMemberExpression(inner.callee)) {
      const jsonMethod = inner.callee.property.name || inner.callee.property.value;
      if (jsonMethod === 'json') {
        const responseVar = t.isIdentifier(inner.callee.object)
          ? inner.callee.object.name
          : memberToString(inner.callee.object) || 'response';
        const field = t.isIdentifier(propNode)
          ? propNode.name
          : t.isStringLiteral(propNode) ? propNode.value : '[computed]';
        return {
          type: 'extract_json',
          action: 'extract_json',
          target: varName,
          resultVar: varName,
          value: field,
          description: `Extract ${responseVar}.json().${field} → {{${varName}}}`,
          metadata: {
            runtime_var: varName,
            capture_source: 'api_extracted',
            capture_method: 'json_field',
            response_var: responseVar,
            json_path: field,
            has_producer: true,
          },
        };
      }
    }
  }

  // Pattern B: const body = await response.json()  (whole JSON body)
  if (t.isAwaitExpression(declInit)) {
    const inner = declInit.argument;
    if (t.isCallExpression(inner) && t.isMemberExpression(inner.callee)) {
      const jsonMethod = inner.callee.property.name || inner.callee.property.value;
      if (jsonMethod === 'json') {
        const responseVar = t.isIdentifier(inner.callee.object)
          ? inner.callee.object.name
          : memberToString(inner.callee.object) || 'response';
        return {
          type: 'extract_json',
          action: 'extract_json',
          target: varName,
          resultVar: varName,
          value: '*',
          description: `Extract ${responseVar}.json() → {{${varName}}}`,
          metadata: {
            runtime_var: varName,
            capture_source: 'api_extracted',
            capture_method: 'json_body',
            response_var: responseVar,
            json_path: '*',
            has_producer: true,
          },
        };
      }
    }
  }

  return null;
}

function extractStaticValue(node) {
  if (!node) return null;
  if (t.isStringLiteral(node)) return node.value;
  if (t.isNumericLiteral(node)) return node.value;
  if (t.isBooleanLiteral(node)) return node.value;
  if (t.isNullLiteral(node)) return null;
  if (t.isTemplateLiteral(node) && node.expressions.length === 0) {
    return node.quasis[0].value.cooked;
  }
  if (t.isArrayExpression(node)) {
    return node.elements.map(extractStaticValue);
  }
  if (t.isObjectExpression(node)) {
    const obj = {};
    for (const prop of node.properties) {
      if (t.isObjectProperty(prop)) {
        const key = propKeyName(prop);
        if (key) obj[key] = extractStaticValue(prop.value);
      }
    }
    return obj;
  }
  return null;
}

function extractObjectDeep(node, ctx) {
  if (!node) return null;
  if (t.isObjectExpression(node)) {
    const obj = {};
    for (const prop of node.properties) {
      if (t.isObjectProperty(prop)) {
        const key = propKeyName(prop);
        if (key) {
          obj[key] = resolveValue(prop.value, ctx);
        }
      }
      if (t.isSpreadElement(prop)) {
        // Mark spread as unresolved
        ctx.unresolvedExpressions.push({
          expression: `...${resolveValue(prop.argument, ctx)}`,
          context: "spread_in_object",
          loc: locOf(prop),
        });
      }
    }
    return obj;
  }
  // If it's an identifier, it might reference a constant
  if (t.isIdentifier(node)) {
    const c = ctx.constants[node.name];
    if (c && typeof c.value === "object") return c.value;
    ctx.unresolvedExpressions.push({
      expression: node.name,
      context: "object_reference",
      loc: locOf(node),
    });
    return { __ref: node.name };
  }
  return resolveValue(node, ctx);
}

function extractObjectShallow(node, ctx) {
  if (!t.isObjectExpression(node)) return {};
  const obj = {};
  for (const prop of node.properties) {
    if (t.isObjectProperty(prop)) {
      const key = propKeyName(prop);
      if (key) obj[key] = resolveValue(prop.value, ctx);
    }
  }
  return obj;
}

// ---------------------------------------------------------------------------
// AST node helpers
// ---------------------------------------------------------------------------
function memberToString(node) {
  if (!node) return null;
  if (t.isThisExpression(node)) return "this";
  if (t.isIdentifier(node)) return node.name;
  if (t.isMemberExpression(node)) {
    const obj = memberToString(node.object);
    const prop = node.computed
      ? (t.isStringLiteral(node.property) ? node.property.value : null)
      : (node.property.name || node.property.value);
    if (obj && prop) return `${obj}.${prop}`;
  }
  return null;
}

function isMemberCall(callee, obj, method) {
  return (
    t.isMemberExpression(callee) &&
    t.isIdentifier(callee.object) &&
    callee.object.name === obj &&
    (callee.property.name === method || callee.property.value === method)
  );
}

// Match this.page.method() pattern
function isThisPageCall(callee, method) {
  if (!t.isMemberExpression(callee)) return false;
  const prop = callee.property.name || callee.property.value;
  if (prop !== method) return false;
  // callee.object should be this.page
  const obj = callee.object;
  if (t.isMemberExpression(obj) && t.isThisExpression(obj.object)) {
    const objProp = obj.property.name || obj.property.value;
    return objProp === "page";
  }
  return false;
}

function isTestCall(callee, testAliases) {
  // test('...', fn), it('...', fn), test.only('...', fn)
  if (t.isIdentifier(callee)) {
    if (callee.name === "test" || callee.name === "it") return true;
    // Recognize variables assigned from test.extend()
    if (testAliases && testAliases.has(callee.name)) return true;
    return false;
  }
  if (t.isMemberExpression(callee) && t.isIdentifier(callee.object)) {
    const obj = callee.object.name;
    const prop = callee.property.name || callee.property.value;
    if ((obj === "test" || obj === "it") && (prop === "only" || prop === "skip" || prop === "fixme")) return true;
    // Recognize myTest.only(...), myTest.skip(...)
    if (testAliases && testAliases.has(obj) && (prop === "only" || prop === "skip" || prop === "fixme" || prop === "describe")) return true;
    return false;
  }
  return false;
}

// ---------------------------------------------------------------------------
// test.each detection helpers
// ---------------------------------------------------------------------------

// tryExtractTestEach detects test.each(data)(name, fn) patterns.
// Returns { dataRows, rowCount } if matched, null otherwise.
// Handles: test.each(data), it.each(data), test.only.each(data), test.skip.each(data).
// ctx is optional — used to resolve named constants like TODO_ITEMS.
function tryExtractTestEach(callee, args_, ctx) {
  // Pattern: test.each(data)(name, fn)
  // The outer call's callee is itself a CallExpression: test.each(data)
  if (!t.isCallExpression(callee)) return null;
  const innerCallee = callee.callee;
  const innerArgs = callee.arguments;
  if (!innerCallee || innerArgs.length === 0) return null;

  // Detect test.each / it.each
  let isEach = false;
  if (t.isMemberExpression(innerCallee)) {
    const prop = innerCallee.property.name || innerCallee.property.value;
    if (prop === "each") {
      const obj = innerCallee.object;
      // test.each or it.each
      if (t.isIdentifier(obj) && (obj.name === "test" || obj.name === "it")) isEach = true;
      // test.only.each or test.skip.each
      if (t.isMemberExpression(obj) && t.isIdentifier(obj.object) &&
          (obj.object.name === "test" || obj.object.name === "it")) isEach = true;
    }
  }
  if (!isEach) return null;

  // Extract the data array (first argument to test.each(data)).
  // Try inline literal first, then fall back to named constant via ctx.constants
  // (e.g. test.each(TODO_ITEMS) where TODO_ITEMS is declared as a const above).
  const dataNode = innerArgs[0];
  let rawData = extractStaticValue(dataNode);
  if ((!rawData || !Array.isArray(rawData)) && ctx && t.isIdentifier(dataNode)) {
    const constEntry = ctx.constants[dataNode.name];
    if (constEntry) {
      const v = constEntry.value;
      if (Array.isArray(v)) rawData = v;
    }
  }
  if (!Array.isArray(rawData) || rawData.length === 0) return null;

  // Each row may be a plain value (string/number) or an array of values.
  const firstRow = rawData[0];
  const rows = rawData;

  return { firstRow, rowCount: rows.length, rawData };
}

// injectTestEachParamsIntoCtx extracts extra param names from the test fn's
// parameters (beyond the first destructured fixture object, e.g. { page }),
// maps them to firstRow values, and injects them into ctx.constants so
// resolveValue() returns the actual value instead of {{paramName}}.
// Returns a record of what was injected for metadata purposes.
function injectTestEachParamsIntoCtx(fnNode, firstRow, ctx) {
  const injected = {};
  if (!fnNode.params || fnNode.params.length < 2) return injected;

  // Params after the first (fixture destructure): these are test.each-bound.
  // test('name', async ({ page }, item) => {}) → extra params = ['item']
  // test('name', async ({ page }, [item, count]) => {}) → extra params from array destructure
  const extraParams = fnNode.params.slice(1);

  // firstRow as an array of values. If firstRow is not an array, wrap it.
  const values = Array.isArray(firstRow) ? firstRow : [firstRow];

  for (let i = 0; i < extraParams.length; i++) {
    const param = extraParams[i];
    if (t.isIdentifier(param) && i < values.length) {
      const val = values[i];
      if (val !== null && val !== undefined) {
        ctx.constants[param.name] = { value: String(val), kind: "test.each" };
        injected[param.name] = String(val);
      }
    } else if (t.isArrayPattern(param)) {
      // Destructured row: async ({ page }, [item, count]) => {}
      for (let j = 0; j < param.elements.length; j++) {
        const el = param.elements[j];
        if (t.isIdentifier(el) && j < values.length) {
          const val = values[j];
          if (val !== null && val !== undefined) {
            ctx.constants[el.name] = { value: String(val), kind: "test.each" };
            injected[el.name] = String(val);
          }
        }
      }
    } else if (t.isObjectPattern(param)) {
      // Destructured row: async ({ page }, { item }) => {} with test.each([{ item: 'val' }, ...])
      // firstRow is an object — map each destructured key to the corresponding object value.
      if (firstRow !== null && typeof firstRow === "object" && !Array.isArray(firstRow)) {
        for (const prop of param.properties) {
          if (!t.isObjectProperty(prop)) continue;
          const keyName = t.isIdentifier(prop.key) ? prop.key.name : null;
          // prop.value is the local binding name — same as key in shorthand { item }
          const localName = t.isIdentifier(prop.value) ? prop.value.name : keyName;
          if (keyName && localName && keyName in firstRow) {
            const val = firstRow[keyName];
            if (val !== null && val !== undefined) {
              ctx.constants[localName] = { value: String(val), kind: "test.each" };
              injected[localName] = String(val);
            }
          }
        }
      }
    }
  }
  return injected;
}

function isHookCall(callee, hookName) {
  if (t.isIdentifier(callee)) return callee.name === hookName;
  if (t.isMemberExpression(callee) && t.isIdentifier(callee.object)) {
    return (
      (callee.object.name === "test" || callee.object.name === "it") &&
      (callee.property.name === hookName || callee.property.value === hookName)
    );
  }
  return false;
}

function isAliasDescribe(callee, testAliases) {
  // myTest.describe('name', fn) where myTest is from test.extend()
  if (!testAliases || !testAliases.size) return false;
  if (t.isMemberExpression(callee) && t.isIdentifier(callee.object)) {
    const prop = callee.property.name || callee.property.value;
    return testAliases.has(callee.object.name) && prop === "describe";
  }
  return false;
}

function propKeyName(prop) {
  if (t.isIdentifier(prop.key)) return prop.key.name;
  if (t.isStringLiteral(prop.key)) return prop.key.value;
  return null;
}

function paramName(param) {
  if (t.isIdentifier(param)) return param.name;
  if (t.isAssignmentPattern(param) && t.isIdentifier(param.left)) return param.left.name;
  if (t.isObjectPattern(param)) return "{...}";
  return "?";
}

function findImportSource(localName, ctx) {
  for (const imp of ctx.imports) {
    for (const spec of imp.specifiers) {
      if (spec.local === localName) return imp.source;
    }
  }
  return null;
}

function locOf(node) {
  if (!node || !node.loc) return null;
  return { line: node.loc.start.line, column: node.loc.start.column };
}

function staticStringArg(node) {
  if (!node) return null;
  if (t.isStringLiteral(node)) return node.value;
  if (t.isTemplateLiteral(node) && node.expressions.length === 0) {
    return node.quasis[0].value.cooked;
  }
  return null;
}

// ---------------------------------------------------------------------------
// Build output
// ---------------------------------------------------------------------------
function buildOutput(ctx) {
  const suites = [];

  // Build suites from describe blocks
  for (const desc of ctx.describes) {
    const beforeSteps = [];
    for (const bh of ctx.beforeEachBlocks) beforeSteps.push(...bh.steps);
    for (const bh of desc.beforeEach) beforeSteps.push(...bh.steps);

    const afterSteps = [];
    for (const ah of desc.afterEach) afterSteps.push(...ah.steps);

    const tests = desc.tests.map((t) => ({
      name: t.name,
      steps: [...beforeSteps, ...t.steps],
      loc: t.loc,
    }));

    suites.push({
      name: desc.name,
      loc: desc.loc,
      tests,
      afterEach: afterSteps,
    });
  }

  // Standalone tests as a default suite
  if (ctx.standaloneTests.length > 0) {
    const beforeSteps = [];
    for (const bh of ctx.beforeEachBlocks) beforeSteps.push(...bh.steps);

    const tests = ctx.standaloneTests.map((t) => ({
      name: t.name,
      steps: [...beforeSteps, ...t.steps],
      loc: t.loc,
    }));

    suites.push({
      name: ctx.filename.replace(/\.(spec|test)\.(ts|js)$/, ""),
      tests,
      isDefault: true,
    });
  }

  // Deduplicate env refs
  const envSet = new Map();
  for (const ref of ctx.envRefs) {
    if (!envSet.has(ref.name)) envSet.set(ref.name, ref);
  }

  // Deduplicate template vars
  const tmplSet = new Map();
  for (const ref of ctx.templateVars) {
    if (!tmplSet.has(ref.name)) tmplSet.set(ref.name, ref);
  }

  // Deduplicate dynamic patterns
  const dynSet = new Map();
  for (const dp of ctx.dynamicPatterns) {
    const key = `${dp.type}:${dp.expression}`;
    if (!dynSet.has(key)) dynSet.set(key, dp);
  }

  return {
    filename: ctx.filename,
    imports: ctx.imports,
    constants: Object.entries(ctx.constants).map(([name, info]) => ({
      name,
      value: info.value,
      kind: info.kind,
      loc: info.loc,
    })),
    testUseConfig: ctx.testUseConfig,
    fixtures: ctx.fixtures,
    fixtureClassMap: ctx.fixtureClassMap,
    classDefs: Object.entries(ctx.classDefs).map(([name, info]) => ({
      name,
      methods: info.methods,
      loc: info.loc,
      fields: info.fields || {},
    })),
    helpers: Object.entries(ctx.helpers).map(([name, info]) => ({
      name,
      params: info.params,
      async: info.async,
      loc: info.loc,
      steps: info.steps || [],
      // note: info.node is intentionally excluded from output
    })),
    suites,
    envRefs: Array.from(envSet.values()),
    templateVars: Array.from(tmplSet.values()),
    dynamicPatterns: Array.from(dynSet.values()),
    unresolvedExpressions: ctx.unresolvedExpressions,
    apiCalls: ctx.apiCalls,
    runtimeVars: ctx.runtimeVars || {},
  };
}

// ---------------------------------------------------------------------------
main();

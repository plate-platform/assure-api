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
  };

  // First pass: collect top-level declarations and imports
  collectTopLevel(ast, ctx);

  // Second pass: traverse for deep extraction
  deepTraverse(ast, ctx, code);

  return buildOutput(ctx);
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

    // Function declarations
    if (t.isFunctionDeclaration(node) && node.id) {
      ctx.helpers[node.id.name] = {
        params: node.params.map(paramName),
        async: node.async,
        loc: locOf(node),
      };
    }

    // Class declarations — extract fields and methods with their step bodies
    if (t.isClassDeclaration(node) && node.id) {
      const className = node.id.name;
      const classFields = extractClassFields(node.body.body);
      const methods = extractClassMethods(node.body.body, ctx, classFields);
      ctx.classDefs[className] = { methods, fields: classFields, loc: locOf(node) };
    }

    // Also handle: const ClassName = class { ... } or export default class { ... }
    if (t.isVariableDeclaration(node)) {
      for (const decl of node.declarations) {
        if (t.isIdentifier(decl.id) && decl.init && t.isClassExpression(decl.init)) {
          const className = decl.id.name;
          const classFields = extractClassFields(decl.init.body.body);
          const methods = extractClassMethods(decl.init.body.body, ctx, classFields);
          ctx.classDefs[className] = { methods, fields: classFields, loc: locOf(node) };
        }
      }
    }

    // Export declarations may wrap class declarations
    if (t.isExportNamedDeclaration(node) && node.declaration) {
      if (t.isClassDeclaration(node.declaration) && node.declaration.id) {
        const className = node.declaration.id.name;
        const classFields = extractClassFields(node.declaration.body.body);
        const methods = extractClassMethods(node.declaration.body.body, ctx, classFields);
        ctx.classDefs[className] = { methods, fields: classFields, loc: locOf(node) };
      }
    }
  }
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
      selector = loc.selector;
      selectorType = loc.selectorType;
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
      // ── Special: expect(...).toPass(callback) / expect.poll(fn) ──────────
      // Instead of treating toPass/poll as a fake assertion step, extract the
      // real steps from the callback body so we surface the actual business logic.
      const toPassSteps = extractToPassCallbackSteps(inner, ctx, code);
      if (toPassSteps !== null) {
        for (const s of toPassSteps) {
          s.loc = s.loc || locOf(stmt);
          s.metadata = Object.assign(s.metadata || {}, {
            wrapped_in: "toPass",
            import_note: "Extracted from expect(...).toPass() retry wrapper",
          });
          testCtx.steps.push(s);
        }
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
      if (decl.init) {
        const inner = t.isAwaitExpression(decl.init) ? decl.init.argument : decl.init;
        if (t.isCallExpression(inner)) {
          const step = matchCallToStep(inner, ctx, code);
          if (step) {
            step.loc = locOf(stmt);
            if (t.isIdentifier(decl.id)) {
              step.resultVar = decl.id.name;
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
  if (t.isForStatement(stmt) || t.isForOfStatement(stmt) || t.isForInStatement(stmt)) {
    if (t.isBlockStatement(stmt.body)) {
      for (const s of stmt.body.body) extractStepsFromStatement(s, ctx, testCtx, code);
    }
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

// ---------------------------------------------------------------------------
// Detect & unwrap expect(...).toPass(callback) / expect.poll(fn) wrappers.
// Returns the array of extracted steps if a toPass/poll wrapper is found,
// or null if this is not a toPass wrapper (caller falls through normally).
// ---------------------------------------------------------------------------
const ASSERTION_WRAPPER_MATCHERS = new Set(["toPass", "toFail", "toPassAsync"]);

function extractToPassCallbackSteps(callExpr, ctx, code) {
  const callee = callExpr.callee;
  if (!t.isMemberExpression(callee)) return null;

  const methodName = callee.property.name || callee.property.value || "";

  // ── expect(...).toPass(callback) ──────────────────────────────────────────
  if (ASSERTION_WRAPPER_MATCHERS.has(methodName)) {
    // The callback is the first argument to toPass()
    const cbArg = callExpr.arguments[0];
    const steps = [];
    if (cbArg && (t.isArrowFunctionExpression(cbArg) || t.isFunctionExpression(cbArg))) {
      extractStepsFromFn(cbArg, ctx, { steps }, code);
    }
    // If we extracted real steps, return them; if not, return empty array to
    // suppress the fake "Assert [complex] toPass [complex]" step.
    return steps;
  }

  // ── expect.poll(fn) / expect.poll(fn).toBe(x) ────────────────────────────
  // expect.poll(fn) — the callee.object might be expect or expect(x).something
  // We detect the poll() call on expect object
  if (methodName === "poll" && t.isMemberExpression(callee.object)) {
    // noop — poll is handled below as part of the outer chain, skip it
  }
  // Top-level: expect.poll(fn).toXxx() — the outer call has .toXxx as method,
  // inner callee.object is expect.poll(fn).
  // We need to check if the inner chain contains poll.
  if (t.isCallExpression(callee.object)) {
    const innerCallee = callee.object.callee;
    if (t.isMemberExpression(innerCallee)) {
      const innerMethod = innerCallee.property.name || innerCallee.property.value || "";
      if (innerMethod === "poll") {
        // Extract the poll callback
        const pollFn = callee.object.arguments[0];
        const steps = [];
        if (pollFn && (t.isArrowFunctionExpression(pollFn) || t.isFunctionExpression(pollFn))) {
          extractStepsFromFn(pollFn, ctx, { steps }, code);
        }
        return steps;
      }
    }
  }

  return null;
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

  // ---- page.click / page.locator().click() ----
  const pageAction = matchPageAction(callExpr, ctx, code);
  if (pageAction) return pageAction;

  // ---- API: request.post/get/put/delete/patch ----
  const apiStep = matchAPICall(callExpr, ctx, code);
  if (apiStep) {
    ctx.apiCalls.push(apiStep);
    return apiStep;
  }

  // ---- expect(...) assertions ----
  const assertStep = matchExpect(callExpr, ctx, code);
  if (assertStep) return assertStep;

  // ---- Helper call: fixture.method() or obj.method() ----
  if (t.isMemberExpression(callee) && t.isIdentifier(callee.object) && t.isIdentifier(callee.property)) {
    const objName = callee.object.name;
    const methodName = callee.property.name;
    // Skip known objects that are handled above
    const knownObjects = new Set(["page", "request", "expect", "test", "console", "JSON", "Math", "Date", "Object", "Array", "Promise"]);
    if (!knownObjects.has(objName)) {
      return {
        type: "helper_call",
        action: `${objName}.${methodName}`,
        target: objName,
        value: args_.map((a) => resolveValue(a, ctx)).join(", "),
        description: `Call ${objName}.${methodName}(${args_.map((a) => resolveValue(a, ctx)).join(", ")})`,
        selector: methodName,
        selectorType: "helper",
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
  newContext:        { objects: ["browser", "request"], action: "new_context",        label: "Create new context" },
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

  // --- Detect POM field access: homePage.addToCart.click() ---
  // flattenMemberChain gives object="homePage.addToCart", calls=[{method:"click"}]
  if (object.includes(".") && !object.startsWith("this.") && !object.startsWith("page.")) {
    const lastDot = object.lastIndexOf(".");
    const instanceName = object.slice(0, lastDot);
    const fieldName = object.slice(lastDot + 1);
    const rootName = instanceName.split(".")[0];
    if (!PLAYWRIGHT_BUILT_IN_ROOTS.has(rootName) && calls.length > 0) {
      const lastCall = calls[calls.length - 1];
      if (PAGE_ACTIONS.has(lastCall.method)) {
        let value = "";
        const actionArgs = lastCall.args;
        if ((lastCall.method === "fill" || lastCall.method === "type" || lastCall.method === "pressSequentially") && actionArgs.length > 0) {
          value = resolveValue(actionArgs[0], ctx);
        }
        const typeMap = { fill: "fill", type: "fill", selectOption: "select",
          click: "click", dblclick: "dblclick", check: "check", uncheck: "uncheck",
          hover: "hover", press: "press_key", pressSequentially: "fill" };
        return {
          type: typeMap[lastCall.method] || lastCall.method,
          action: lastCall.method,
          selector: `${instanceName}.${fieldName}`,
          selectorType: "pom_field",
          value,
          target: `${instanceName}.${fieldName}`,
          description: buildPageActionDesc(lastCall.method, `${instanceName}.${fieldName}`, value),
          metadata: { pom_instance: instanceName, pom_field: fieldName },
        };
      }
    }
  }

  // --- Detect POM locator-factory call: homePage.productId(id).click() ---
  // object="homePage", calls=[{method:"productId", args:[...]}, {method:"click"}]
  if (!object.includes(".") && !PLAYWRIGHT_BUILT_IN_ROOTS.has(object) && calls.length >= 2) {
    const lastCall = calls[calls.length - 1];
    const factoryCall = calls[calls.length - 2];
    if (PAGE_ACTIONS.has(lastCall.method) && !PAGE_ACTIONS.has(factoryCall.method) && !LOCATOR_METHODS.has(factoryCall.method)) {
      let value = "";
      const actionArgs = lastCall.args;
      if ((lastCall.method === "fill" || lastCall.method === "type" || lastCall.method === "pressSequentially") && actionArgs.length > 0) {
        value = resolveValue(actionArgs[0], ctx);
      }
      const factoryArgsStr = factoryCall.args.map(a => resolveValue(a, ctx)).join(", ");
      const selectorExpr = `${object}.${factoryCall.method}(${factoryArgsStr})`;
      const typeMap = { fill: "fill", type: "fill", selectOption: "select",
        click: "click", dblclick: "dblclick", check: "check", uncheck: "uncheck",
        hover: "hover", press: "press_key", pressSequentially: "fill" };
      return {
        type: typeMap[lastCall.method] || lastCall.method,
        action: lastCall.method,
        selector: selectorExpr,
        selectorType: "pom_method",
        value,
        target: `${object}.${factoryCall.method}`,
        description: buildPageActionDesc(lastCall.method, selectorExpr, value),
        metadata: { pom_instance: object, pom_method: factoryCall.method, pom_method_args: factoryArgsStr },
      };
    }
  }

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

  // Accept "page", "this.page", or "<instance>.page" as the root
  if (object !== "page" && object !== "this.page" && !object.endsWith(".page")) return null;

  let selector = null;
  let selectorType = null;
  let action = null;
  let value = null;
  let actionArgs = [];

  for (const { method, args: methodArgs } of calls) {
    if (LOCATOR_METHODS.has(method)) {
      const loc = resolveLocator(method, methodArgs, ctx);
      selector = loc.selector;
      selectorType = loc.selectorType;
    } else if (PAGE_ACTIONS.has(method)) {
      action = method;
      actionArgs = methodArgs;
    }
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

  // Extract value for fill/type actions
  if ((action === "fill" || action === "type" || action === "pressSequentially") && actionArgs.length > 0) {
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
      resolvedSelector = loc.selector;
      resolvedType = loc.selectorType;
    } else if (PAGE_ACTIONS.has(method)) {
      action = method;
      actionArgs = methodArgs;
    }
  }

  if (!action) return null;

  let value = null;
  if ((action === "fill" || action === "type" || action === "pressSequentially") && actionArgs.length > 0) {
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
    default:
      return { selector: arg, selectorType: "css" };
  }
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

  // Reject framework wrapper/retry matchers — these are not real assertion steps.
  // They are handled by extractToPassCallbackSteps or suppressed entirely.
  if (ASSERTION_WRAPPER_MATCHERS.has(assertion) || assertion === "poll") {
    return null;
  }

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

  // Detect unresolved page-object locator chains:
  // e.g. checkoutPage.success.first(...) — a multi-hop chain that is NOT a Playwright
  // page/locator method. These are page-object patterns that require helper resolution.
  // We flag them with low confidence so the pipeline can downgrade accordingly.
  const isUnresolvedPageObject = isPageObjectChain(subjectNode, ctx);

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
    confidence: isUnresolvedPageObject ? 30 : undefined,
    unresolved_locator: isUnresolvedPageObject || undefined,
  };
}

// Detect whether a subject node is an unresolved page-object locator chain.
// e.g. checkoutPage.success.first() — the root is not "page" or "request",
// and it chains through member accesses that aren't Playwright built-in locators.
const PLAYWRIGHT_BUILT_IN_ROOTS = new Set(["page", "request", "context", "browser", "response", "expect"]);

function isPageObjectChain(node, ctx) {
  if (!node) return false;
  // Unwrap call expression — e.g. checkoutPage.success.first(...)
  if (t.isCallExpression(node)) node = node.callee;

  // Walk member chain to find root identifier
  let cur = node;
  let depth = 0;
  while (t.isMemberExpression(cur)) {
    cur = cur.object;
    depth++;
  }
  // Unwrap call at root — e.g. checkoutPage.getList().first
  if (t.isCallExpression(cur)) cur = cur.callee;
  while (t.isMemberExpression(cur)) { cur = cur.object; depth++; }

  if (!t.isIdentifier(cur)) return false;
  const rootName = cur.name;

  // If root is a known Playwright object, it's fine
  if (PLAYWRIGHT_BUILT_IN_ROOTS.has(rootName)) return false;
  // If root is "this", it's a class method — potentially a page object
  if (rootName === "this") return depth > 0;
  // If it's a known fixture (from ctx.fixtures) it's probably a page object
  const isFixture = ctx.fixtures.some((f) => f.name === rootName);
  if (isFixture && depth > 0) return true;
  // Multi-hop chains on non-page, non-known objects → page object pattern
  if (depth >= 1 && rootName[0] >= "a" && rootName[0] <= "z") return true;

  return false;
}

// Extract locator info from the subject of an expect() call
function extractAssertionLocatorInfo(subjectNode, ctx) {
  if (!subjectNode) return {};

  // Simple identifier: expect(page), expect(response)
  if (t.isIdentifier(subjectNode)) return { label: subjectNode.name, kind: "identifier" };

  // Call expression chain: page.locator('x'), page.getByText('y'), etc.
  if (t.isCallExpression(subjectNode)) {
    const chain = flattenMemberChain(subjectNode);
    if (chain) {
      const { object, calls } = chain;
      // Look for locator methods in the chain to extract selector
      let selector = null, selectorType = null, label = null;
      for (const { method, args: mArgs } of calls) {
        if (LOCATOR_METHODS.has(method) && mArgs.length > 0) {
          const loc = resolveLocator(method, mArgs, ctx);
          selector = loc.selector;
          selectorType = loc.selectorType;
          // Build a friendly label from the locator
          label = buildLocatorLabel(method, mArgs, ctx);
        }
      }
      // If no locator found, it might be response.status(), etc.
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
    if (c && typeof c.value === "string") return c.value;
    return node.name;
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
      fields: info.fields
        ? Object.entries(info.fields).map(([fieldName, fi]) => ({
            name: fieldName,
            selector: fi.selector,
            selectorType: fi.selectorType,
          }))
        : [],
      loc: info.loc,
    })),
    helpers: Object.entries(ctx.helpers).map(([name, info]) => ({
      name,
      params: info.params,
      async: info.async,
      loc: info.loc,
    })),
    suites,
    envRefs: Array.from(envSet.values()),
    templateVars: Array.from(tmplSet.values()),
    dynamicPatterns: Array.from(dynSet.values()),
    unresolvedExpressions: ctx.unresolvedExpressions,
    apiCalls: ctx.apiCalls,
  };
}

// ---------------------------------------------------------------------------
main();
